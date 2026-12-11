// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package atif maps a trajectory of the Trajectory Store to a document in the
// Agent Trajectory Interchange Format (ATIF) of the Harbor project, and
// checks that a document is valid ATIF.
//
// The mapping is the one that "ATIF mapping" in the Trajectory Store
// specification defines. It is a pure function of what GetTrajectory returns
// with include_details: the summary and every turn. The store has no call
// for it.
package atif

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// SchemaVersion is the ATIF version of the documents that Document builds
// and that Validate accepts.
const SchemaVersion = "ATIF-v1.8"

// ExtensionKey is the key of the object, in the extra object of the root and
// of every step, that holds the fields ATIF does not have.
const ExtensionKey = "rl_blocks"

// ErrNoSteps is what Document returns for a trajectory without a step. ATIF
// requires one, so such a trajectory has no document.
var ErrNoSteps = errors.New("the trajectory has no steps, and ATIF requires one")

type object = map[string]any

func setString(o object, key, value string) {
	if value != "" {
		o[key] = value
	}
}

func setStruct(o object, key string, value *structpb.Struct) {
	if len(value.GetFields()) > 0 {
		o[key] = value.AsMap()
	}
}

// formatTime writes a time the way the JSON form of a protobuf timestamp
// does: RFC 3339 in UTC, with 0, 3, 6 or 9 digits after the second.
func formatTime(ts *timestamppb.Timestamp) string {
	t := ts.AsTime()
	s := t.Format("2006-01-02T15:04:05")
	switch ns := t.Nanosecond(); {
	case ns == 0:
	case ns%1e6 == 0:
		s += fmt.Sprintf(".%03d", ns/1e6)
	case ns%1e3 == 0:
		s += fmt.Sprintf(".%06d", ns/1e3)
	default:
		s += fmt.Sprintf(".%09d", ns)
	}
	return s + "Z"
}

// content maps a content to a string, or to an array of parts when it has
// parts. It reports false for a content that holds nothing.
func content(c *pb.Content) (any, bool) {
	if len(c.GetParts()) == 0 {
		return c.GetText(), c.GetText() != ""
	}
	parts := []any{}
	for _, part := range c.GetParts() {
		switch p := part.GetPart().(type) {
		case *pb.ContentPart_Text:
			parts = append(parts, object{"type": "text", "text": p.Text})
		case *pb.ContentPart_Image:
			parts = append(parts, object{"type": "image", "source": object{"media_type": p.Image.GetMediaType(), "path": p.Image.GetPath()}})
		case *pb.ContentPart_Audio:
			source := object{"media_type": p.Audio.GetMediaType(), "path": p.Audio.GetPath()}
			if p.Audio != nil && p.Audio.DurationSec != nil {
				source["duration_sec"] = p.Audio.GetDurationSec()
			}
			parts = append(parts, object{"type": "audio", "source": source})
		}
	}
	return parts, true
}

func result(r *pb.ObservationResult) object {
	o := object{}
	setString(o, "source_call_id", r.GetSourceCallId())
	if value, ok := content(r.GetContent()); ok {
		o["content"] = value
	}
	if refs := r.GetSubagentTrajectoryRef(); len(refs) > 0 {
		list := []any{}
		for _, ref := range refs {
			item := object{}
			setString(item, "trajectory_id", ref.GetTrajectoryId())
			setString(item, "trajectory_path", ref.GetTrajectoryPath())
			setString(item, "session_id", ref.GetSessionId())
			setStruct(item, "extra", ref.GetExtra())
			list = append(list, item)
		}
		o["subagent_trajectory_ref"] = list
	}
	setStruct(o, "extra", r.GetExtra())
	return o
}

// withExtension returns the caller's extra data with the extension object
// added under ExtensionKey.
func withExtension(extra *structpb.Struct, extension object) object {
	o := object{}
	for k, v := range extra.AsMap() {
		o[k] = v
	}
	o[ExtensionKey] = extension
	return o
}

// totals adds up the metrics of the steps for ATIF's final_metrics. A total
// exists only when a step sets the field it sums.
type totals struct {
	prompt, completion, cached          int64
	cost                                float64
	hasPrompt, hasCompletion, hasCached bool
	hasCost                             bool
}

func (t *totals) add(m *pb.Metrics) {
	if m == nil {
		return
	}
	if m.PromptTokens != nil {
		t.prompt, t.hasPrompt = t.prompt+int64(m.GetPromptTokens()), true
	}
	if m.CompletionTokens != nil {
		t.completion, t.hasCompletion = t.completion+int64(m.GetCompletionTokens()), true
	}
	if m.CachedTokens != nil {
		t.cached, t.hasCached = t.cached+int64(m.GetCachedTokens()), true
	}
	if m.CostUsd != nil {
		t.cost, t.hasCost = t.cost+m.GetCostUsd(), true
	}
}

// step maps one step. input is the model input of an agent step, rebuilt
// from the prefix it shares with the agent step before it.
func step(turn *pb.Turn, s *pb.Step, input []int32) (object, error) {
	o := object{"step_id": s.GetStepId()}
	switch s.GetSource() {
	case pb.StepSource_STEP_SOURCE_SYSTEM:
		o["source"] = "system"
	case pb.StepSource_STEP_SOURCE_USER:
		o["source"] = "user"
	case pb.StepSource_STEP_SOURCE_AGENT:
		o["source"] = "agent"
	default:
		return nil, fmt.Errorf("step %d has the source %d, which ATIF does not have", s.GetStepId(), int32(s.GetSource()))
	}
	ts := s.GetTimestamp()
	if ts == nil {
		ts = turn.GetCreateTime()
	}
	if ts != nil {
		o["timestamp"] = formatTime(ts)
	}
	message, ok := content(s.GetMessage())
	if !ok {
		message = ""
	}
	o["message"] = message
	setString(o, "model_name", s.GetModelName())
	switch effort := s.GetReasoningEffort().(type) {
	case *pb.Step_ReasoningEffortLabel:
		setString(o, "reasoning_effort", effort.ReasoningEffortLabel)
	case *pb.Step_ReasoningEffortScore:
		o["reasoning_effort"] = effort.ReasoningEffortScore
	}
	setString(o, "reasoning_content", s.GetReasoningContent())
	if calls := s.GetToolCalls(); len(calls) > 0 {
		list := []any{}
		for _, call := range calls {
			item := object{"tool_call_id": call.GetToolCallId(), "function_name": call.GetFunctionName(), "arguments": object{}}
			setStruct(item, "arguments", call.GetArguments())
			setStruct(item, "extra", call.GetExtra())
			list = append(list, item)
		}
		o["tool_calls"] = list
	}
	metrics := object{}
	if m := s.GetMetrics(); m != nil {
		if m.PromptTokens != nil {
			metrics["prompt_tokens"] = m.GetPromptTokens()
		}
		if m.CompletionTokens != nil {
			metrics["completion_tokens"] = m.GetCompletionTokens()
		}
		if m.CachedTokens != nil {
			metrics["cached_tokens"] = m.GetCachedTokens()
		}
		if m.CostUsd != nil {
			metrics["cost_usd"] = m.GetCostUsd()
		}
		if ids := m.GetCompletionTokenIds(); len(ids) > 0 {
			metrics["completion_token_ids"] = slices.Clone(ids)
		}
		if logprobs := m.GetLogprobs(); len(logprobs) > 0 {
			metrics["logprobs"] = slices.Clone(logprobs)
		}
		setStruct(metrics, "extra", m.GetExtra())
	}
	if len(input) > 0 {
		metrics["prompt_token_ids"] = input
	}
	if len(metrics) > 0 {
		o["metrics"] = metrics
	}
	if s.LlmCallCount != nil {
		o["llm_call_count"] = s.GetLlmCallCount()
	}
	if s.IsCopiedContext != nil {
		o["is_copied_context"] = s.GetIsCopiedContext()
	}
	extension := object{"turn_index": turn.GetIndex()}
	if s.GetSource() == pb.StepSource_STEP_SOURCE_AGENT {
		// Always written on an agent step: an empty policy version counts as
		// a value.
		extension["policy_version"] = s.GetPolicyVersion()
	}
	if s.Reward != nil {
		extension["reward"] = s.GetReward()
	}
	if s.Done != nil {
		extension["done"] = s.GetDone()
	}
	if s.GetPromptPrefixLen() != 0 {
		extension["prompt_prefix_len"] = s.GetPromptPrefixLen()
	}
	o["extra"] = withExtension(s.GetExtra(), extension)
	return o, nil
}

// Read reads one trajectory for Document: the summary with its details, and
// the turns that the summary counts. A read may carry turns that were
// appended after the store read the summary. Read leaves them out, so that
// the summary and the turns describe one state of the trajectory.
func Read(ctx context.Context, client pb.TrajectoryStoreClient, runID, trajectoryID string, opts ...grpc.CallOption) (*pb.TrajectorySummary, []*pb.Turn, error) {
	stream, err := client.GetTrajectory(ctx, &pb.GetTrajectoryRequest{RunId: runID, TrajectoryId: trajectoryID, IncludeDetails: true}, opts...)
	if err != nil {
		return nil, nil, err
	}
	var (
		summary *pb.TrajectorySummary
		turns   []*pb.Turn
	)
	for {
		item, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if item.GetSummary() != nil {
			summary = item.GetSummary()
		} else if item.GetTurn() != nil {
			turns = append(turns, item.GetTurn())
		}
	}
	if summary == nil {
		return nil, nil, errors.New("the store returned no summary")
	}
	if len(turns) > int(summary.GetNumTurns()) {
		turns = turns[:summary.GetNumTurns()]
	}
	return summary, turns, nil
}

// Document maps a stored trajectory to an ATIF document, as a JSON object.
// summary and turns are what GetTrajectory returns for the whole trajectory
// with include_details, cut to the turns that the summary counts, as Read
// does. Without the details the document lacks the agent, the notes and the
// extra data of the trajectory. The document shares nothing with its input.
//
// It returns ErrNoSteps for a trajectory without a step, and another error
// for input that is not one state of a trajectory: a number of turns that
// is not the summary's num_turns, turns that do not start at index 0 or
// leave one out, results with no agent step before them, or a
// prompt_prefix_len above the length of the sequence it refers to.
func Document(summary *pb.TrajectorySummary, turns []*pb.Turn) (map[string]any, error) {
	if len(turns) != int(summary.GetNumTurns()) {
		return nil, fmt.Errorf("the summary counts %d turns and %d were given: the mapping needs the summary and exactly its turns", summary.GetNumTurns(), len(turns))
	}
	var (
		steps []any
		// agent is the mapped step of the last agent step so far, which the
		// results of later turns belong to. sequence is its full sequence:
		// the token ids of its input and of its reply.
		agent    object
		sequence []int32
		sum      totals
	)
	for i, turn := range turns {
		if int(turn.GetIndex()) != i {
			return nil, fmt.Errorf("position %d holds the turn with index %d: the mapping needs every turn, from the first", i, turn.GetIndex())
		}
		if results := turn.GetResults(); len(results) > 0 {
			if agent == nil {
				return nil, fmt.Errorf("turn %d carries results and no agent step comes before it", i)
			}
			observation, _ := agent["observation"].(object)
			if observation == nil {
				observation = object{"results": []any{}}
				agent["observation"] = observation
			}
			list := observation["results"].([]any)
			for _, r := range results {
				list = append(list, result(r))
			}
			observation["results"] = list
		}
		for _, s := range turn.GetSteps() {
			var input []int32
			isAgent := s.GetSource() == pb.StepSource_STEP_SOURCE_AGENT
			if isAgent {
				prefix := int(s.GetPromptPrefixLen())
				if prefix < 0 || prefix > len(sequence) {
					return nil, fmt.Errorf("step %d has prompt_prefix_len %d, and the full sequence of the agent step before it has %d tokens", s.GetStepId(), prefix, len(sequence))
				}
				input = make([]int32, 0, prefix+len(s.GetPromptSuffixTokenIds()))
				input = append(append(input, sequence[:prefix]...), s.GetPromptSuffixTokenIds()...)
				completion := s.GetMetrics().GetCompletionTokenIds()
				sequence = make([]int32, 0, len(input)+len(completion))
				sequence = append(append(sequence, input...), completion...)
			}
			mapped, err := step(turn, s, input)
			if err != nil {
				return nil, err
			}
			sum.add(s.GetMetrics())
			steps = append(steps, mapped)
			if isAgent {
				agent = mapped
			}
		}
	}
	if len(steps) == 0 {
		return nil, ErrNoSteps
	}

	description := summary.GetDescription()
	agentInfo := object{"name": description.GetAgent().GetName(), "version": description.GetAgent().GetVersion()}
	setString(agentInfo, "model_name", description.GetAgent().GetModelName())
	if tools := description.GetAgent().GetToolDefinitions(); len(tools) > 0 {
		list := []any{}
		for _, tool := range tools {
			list = append(list, tool.AsMap())
		}
		agentInfo["tool_definitions"] = list
	}
	setStruct(agentInfo, "extra", description.GetAgent().GetExtra())

	final := object{"total_steps": len(steps)}
	if sum.hasPrompt {
		final["total_prompt_tokens"] = sum.prompt
	}
	if sum.hasCompletion {
		final["total_completion_tokens"] = sum.completion
	}
	if sum.hasCached {
		final["total_cached_tokens"] = sum.cached
	}
	if sum.hasCost {
		final["total_cost_usd"] = sum.cost
	}
	setStruct(final, "extra", summary.GetMetrics())

	extension := object{
		"run_id":                summary.GetRunId(),
		"status":                strings.TrimPrefix(summary.GetStatus().String(), "TRAJECTORY_STATUS_"),
		"num_turns":             summary.GetNumTurns(),
		"first_policy_version":  summary.GetFirstPolicyVersion(),
		"last_policy_version":   summary.GetLastPolicyVersion(),
		"mixed_policy_versions": summary.GetMixedPolicyVersions(),
		"takeovers":             summary.GetTakeovers(),
		"create_time":           formatTime(summary.GetCreateTime()),
		"update_time":           formatTime(summary.GetUpdateTime()),
	}
	setString(extension, "sample_key", description.GetSampleKey())
	setString(extension, "task_id", description.GetTaskId())
	setString(extension, "group_id", description.GetGroupId())
	if description != nil && description.GroupIndex != nil {
		extension["group_index"] = description.GetGroupIndex()
	}
	if description.GetAttempt() != 0 {
		extension["attempt"] = description.GetAttempt()
	}
	if labels := description.GetLabels(); len(labels) > 0 {
		o := object{}
		for k, v := range labels {
			o[k] = v
		}
		extension["labels"] = o
	}
	if summary != nil && summary.TotalReward != nil {
		extension["total_reward"] = summary.GetTotalReward()
	}
	setString(extension, "outcome", summary.GetOutcome())
	if checkpoints := summary.GetCheckpoints(); len(checkpoints) > 0 {
		list := []any{}
		for _, cp := range checkpoints {
			list = append(list, object{"num_turns": cp.GetNumTurns(), "reference": cp.GetReference(), "create_time": formatTime(cp.GetCreateTime())})
		}
		extension["checkpoints"] = list
	}
	if summary.GetFinishTime() != nil {
		extension["finish_time"] = formatTime(summary.GetFinishTime())
	}

	doc := object{
		"schema_version": SchemaVersion,
		"trajectory_id":  summary.GetTrajectoryId(),
		"agent":          agentInfo,
		"steps":          steps,
		"final_metrics":  final,
		"extra":          withExtension(description.GetExtra(), extension),
	}
	setString(doc, "session_id", description.GetSessionId())
	setString(doc, "notes", description.GetNotes())
	setString(doc, "continued_trajectory_ref", description.GetContinuedTrajectoryRef())
	return doc, nil
}

// Marshal is Document encoded as JSON text.
func Marshal(summary *pb.TrajectorySummary, turns []*pb.Turn) ([]byte, error) {
	doc, err := Document(summary, turns)
	if err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}
