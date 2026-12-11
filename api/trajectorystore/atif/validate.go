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

package atif

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// The media types that ATIF v1.8 allows.
var (
	imageMediaTypes = []string{"image/jpeg", "image/png", "image/gif", "image/webp"}
	audioMediaTypes = []string{"audio/wav", "audio/mpeg", "audio/mp4", "audio/aac", "audio/ogg", "audio/flac", "audio/webm", "audio/aiff"}
)

// Validate checks that a JSON text is a valid ATIF v1.8 trajectory. It
// applies the rules of Harbor's trajectory format RFC and of its reference
// models: required fields, the type of every field, no field that ATIF does
// not have, step ids that run from 1, fields that only an agent step may
// carry, and results that name a tool call of their own step. A field that
// is null counts as left out, as it does in the reference models.
//
// It returns nil for a valid document, and otherwise an error that names
// what is wrong and where, for up to ten problems.
func Validate(document []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(document))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return fmt.Errorf("not JSON: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("text follows the JSON value")
	}
	v := &validator{}
	v.trajectory("$", root)
	if len(v.problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(v.problems, "\n"))
}

type validator struct {
	problems []string
}

func (v *validator) failf(path, format string, args ...any) {
	if len(v.problems) < 10 {
		v.problems = append(v.problems, path+": "+fmt.Sprintf(format, args...))
	}
}

// object checks that value is a JSON object with no key but those allowed.
func (v *validator) object(path string, value any, allowed ...string) (map[string]any, bool) {
	o, ok := value.(map[string]any)
	if !ok {
		v.failf(path, "must be an object")
		return nil, false
	}
	for key := range o {
		if !slices.Contains(allowed, key) {
			v.failf(path, "has the field %q, which ATIF does not have here", key)
		}
	}
	return o, true
}

// field returns a field that is present and not null. It reports a problem
// when a required field is missing.
func (v *validator) field(path string, o map[string]any, key string, required bool) (any, bool) {
	value, ok := o[key]
	if !ok || value == nil {
		if required {
			v.failf(path, "lacks the required field %q", key)
		}
		return nil, false
	}
	return value, true
}

func (v *validator) str(path string, o map[string]any, key string, required bool) (string, bool) {
	value, ok := v.field(path, o, key, required)
	if !ok {
		return "", false
	}
	s, isString := value.(string)
	if !isString {
		v.failf(path+"."+key, "must be a string")
	}
	return s, isString
}

func asInt(value any) (int64, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	if i, err := n.Int64(); err == nil {
		return i, true
	}
	f, err := n.Float64()
	return int64(f), err == nil && f == float64(int64(f))
}

func asNumber(value any) (float64, bool) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

// integer checks an optional integer field. With atLeast it must not be
// below that value.
func (v *validator) integer(path string, o map[string]any, key string, atLeast ...int64) (int64, bool) {
	value, ok := v.field(path, o, key, false)
	if !ok {
		return 0, false
	}
	i, isInteger := asInt(value)
	switch {
	case !isInteger:
		v.failf(path+"."+key, "must be an integer")
	case len(atLeast) > 0 && i < atLeast[0]:
		v.failf(path+"."+key, "must not be below %d", atLeast[0])
	}
	return i, isInteger
}

func (v *validator) number(path string, o map[string]any, key string) {
	if value, ok := v.field(path, o, key, false); ok {
		if _, isNum := asNumber(value); !isNum {
			v.failf(path+"."+key, "must be a number")
		}
	}
}

// extra checks an optional extra object, which may hold anything.
func (v *validator) extra(path string, o map[string]any) {
	if value, ok := v.field(path, o, "extra", false); ok {
		if _, isObject := value.(map[string]any); !isObject {
			v.failf(path+".extra", "must be an object")
		}
	}
}

// list returns an optional array field.
func (v *validator) list(path string, o map[string]any, key string, required bool) ([]any, bool) {
	value, ok := v.field(path, o, key, required)
	if !ok {
		return nil, false
	}
	l, isList := value.([]any)
	if !isList {
		v.failf(path+"."+key, "must be an array")
	}
	return l, isList
}

// numbers checks an optional array of integers or of numbers.
func (v *validator) numbers(path string, o map[string]any, key string, integers bool) {
	l, ok := v.list(path, o, key, false)
	if !ok {
		return
	}
	for i, item := range l {
		_, isNum := asNumber(item)
		if _, isInteger := asInt(item); !isNum || (integers && !isInteger) {
			v.failf(fmt.Sprintf("%s.%s[%d]", path, key, i), "must be a number of the kind ATIF gives this array")
			return
		}
	}
}

func (v *validator) trajectory(path string, value any) {
	o, ok := v.object(path, value, "schema_version", "session_id", "trajectory_id", "agent", "steps", "notes", "final_metrics",
		"continued_trajectory_ref", "extra", "subagent_trajectories")
	if !ok {
		return
	}
	if version, ok := v.str(path, o, "schema_version", true); ok && version != SchemaVersion {
		v.failf(path+".schema_version", "is %q, and this validator checks %s", version, SchemaVersion)
	}
	for _, key := range []string{"session_id", "trajectory_id", "notes", "continued_trajectory_ref"} {
		v.str(path, o, key, false)
	}
	v.extra(path, o)
	if agent, ok := v.field(path, o, "agent", true); ok {
		if a, ok := v.object(path+".agent", agent, "name", "version", "model_name", "tool_definitions", "extra"); ok {
			v.str(path+".agent", a, "name", true)
			v.str(path+".agent", a, "version", true)
			v.str(path+".agent", a, "model_name", false)
			v.extra(path+".agent", a)
			if tools, ok := v.list(path+".agent", a, "tool_definitions", false); ok {
				for i, tool := range tools {
					if _, isObject := tool.(map[string]any); !isObject {
						v.failf(fmt.Sprintf("%s.agent.tool_definitions[%d]", path, i), "must be an object")
					}
				}
			}
		}
	}
	if final, ok := v.field(path, o, "final_metrics", false); ok {
		at := path + ".final_metrics"
		if f, ok := v.object(at, final, "total_prompt_tokens", "total_completion_tokens", "total_cached_tokens", "total_cost_usd", "total_steps", "extra"); ok {
			for _, key := range []string{"total_prompt_tokens", "total_completion_tokens", "total_cached_tokens"} {
				v.integer(at, f, key)
			}
			v.integer(at, f, "total_steps", 0)
			v.number(at, f, "total_cost_usd")
			v.extra(at, f)
		}
	}
	steps, ok := v.list(path, o, "steps", true)
	if ok && len(steps) == 0 {
		v.failf(path+".steps", "must hold at least one step")
	}
	for i, item := range steps {
		v.step(fmt.Sprintf("%s.steps[%d]", path, i), item, int64(i+1))
	}
	if subagents, ok := v.list(path, o, "subagent_trajectories", false); ok {
		seen := map[string]bool{}
		for i, sub := range subagents {
			at := fmt.Sprintf("%s.subagent_trajectories[%d]", path, i)
			v.trajectory(at, sub)
			s, _ := sub.(map[string]any)
			id, _ := s["trajectory_id"].(string)
			switch {
			case id == "":
				v.failf(at, "lacks trajectory_id, which an embedded subagent must have")
			case seen[id]:
				v.failf(at, "has the trajectory_id %q, which another embedded subagent has", id)
			}
			seen[id] = true
		}
	}
}

// content checks a message or the content of a result: a string, or an
// array of content parts.
func (v *validator) content(path string, value any) {
	if _, isString := value.(string); isString {
		return
	}
	parts, ok := value.([]any)
	if !ok {
		v.failf(path, "must be a string or an array of content parts")
		return
	}
	for i, part := range parts {
		at := fmt.Sprintf("%s[%d]", path, i)
		p, ok := v.object(at, part, "type", "text", "source")
		if !ok {
			continue
		}
		kind, _ := v.str(at, p, "type", true)
		_, hasText := v.field(at, p, "text", false)
		source, hasSource := v.field(at, p, "source", false)
		switch kind {
		case "text":
			if _, ok := v.str(at, p, "text", true); !ok || hasSource {
				v.failf(at, "a text part must have text and no source")
			}
		case "image", "audio":
			if hasText || !hasSource {
				v.failf(at, "an %s part must have a source and no text", kind)
				continue
			}
			allowed, types := []string{"media_type", "path"}, imageMediaTypes
			if kind == "audio" {
				allowed, types = append(allowed, "duration_sec"), audioMediaTypes
			}
			s, ok := v.object(at+".source", source, allowed...)
			if !ok {
				continue
			}
			if mediaType, ok := v.str(at+".source", s, "media_type", true); ok && !slices.Contains(types, mediaType) {
				v.failf(at+".source.media_type", "is %q, which is not a media type that ATIF allows for %s", mediaType, kind)
			}
			v.str(at+".source", s, "path", true)
			if duration, ok := v.field(at+".source", s, "duration_sec", false); ok {
				if d, isNum := asNumber(duration); !isNum || d < 0 {
					v.failf(at+".source.duration_sec", "must be a number that is not negative")
				}
			}
		default:
			v.failf(at+".type", "must be text, image or audio")
		}
	}
}

func (v *validator) step(path string, value any, wantID int64) {
	o, ok := v.object(path, value, "step_id", "timestamp", "source", "model_name", "reasoning_effort", "message", "reasoning_content",
		"tool_calls", "observation", "metrics", "extra", "llm_call_count", "is_copied_context")
	if !ok {
		return
	}
	if id, ok := v.field(path, o, "step_id", true); ok {
		if i, isInteger := asInt(id); !isInteger || i != wantID {
			v.failf(path+".step_id", "must be %d: step ids run from 1 with none missing", wantID)
		}
	}
	if ts, ok := v.str(path, o, "timestamp", false); ok {
		if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
			v.failf(path+".timestamp", "is not a time in ISO 8601 form: %v", err)
		}
	}
	source, _ := v.str(path, o, "source", true)
	if source != "system" && source != "user" && source != "agent" {
		v.failf(path+".source", "must be system, user or agent")
	}
	if message, ok := v.field(path, o, "message", true); ok {
		v.content(path+".message", message)
	}
	v.str(path, o, "model_name", false)
	v.str(path, o, "reasoning_content", false)
	if effort, ok := v.field(path, o, "reasoning_effort", false); ok {
		_, isString := effort.(string)
		if _, isNum := asNumber(effort); !isString && !isNum {
			v.failf(path+".reasoning_effort", "must be a string or a number")
		}
	}
	if copied, ok := v.field(path, o, "is_copied_context", false); ok {
		if _, isBool := copied.(bool); !isBool {
			v.failf(path+".is_copied_context", "must be true or false")
		}
	}
	v.extra(path, o)
	calls, llmOnly := []string{}, []string{"metrics", "reasoning_content"}
	if list, ok := v.list(path, o, "tool_calls", false); ok {
		for i, call := range list {
			at := fmt.Sprintf("%s.tool_calls[%d]", path, i)
			c, ok := v.object(at, call, "tool_call_id", "function_name", "arguments", "extra")
			if !ok {
				continue
			}
			if id, ok := v.str(at, c, "tool_call_id", true); ok {
				calls = append(calls, id)
			}
			v.str(at, c, "function_name", true)
			if arguments, ok := v.field(at, c, "arguments", true); ok {
				if _, isObject := arguments.(map[string]any); !isObject {
					v.failf(at+".arguments", "must be an object")
				}
			}
			v.extra(at, c)
		}
	}
	if observation, ok := v.field(path, o, "observation", false); ok {
		v.observation(path+".observation", observation, calls)
	}
	if metrics, ok := v.field(path, o, "metrics", false); ok {
		at := path + ".metrics"
		if m, ok := v.object(at, metrics, "prompt_tokens", "completion_tokens", "cached_tokens", "cost_usd", "prompt_token_ids",
			"completion_token_ids", "logprobs", "extra"); ok {
			// The reference models put no lower bound on the token counts
			// or on the totals of final_metrics, so a negative one is valid
			// ATIF. They bound llm_call_count and total_steps at 0.
			for _, key := range []string{"prompt_tokens", "completion_tokens", "cached_tokens"} {
				v.integer(at, m, key)
			}
			v.number(at, m, "cost_usd")
			v.numbers(at, m, "prompt_token_ids", true)
			v.numbers(at, m, "completion_token_ids", true)
			v.numbers(at, m, "logprobs", false)
			v.extra(at, m)
		}
	}
	count, counted := v.integer(path, o, "llm_call_count", 0)
	if source == "system" || source == "user" {
		for _, key := range []string{"model_name", "reasoning_effort", "reasoning_content", "tool_calls", "metrics"} {
			if _, set := v.field(path, o, key, false); set {
				v.failf(path+"."+key, "is set on a %s step, and only an agent step may carry it", source)
			}
		}
	} else if source == "agent" && counted && count == 0 {
		for _, key := range llmOnly {
			if _, set := v.field(path, o, key, false); set {
				v.failf(path+"."+key, "is set on an agent step with llm_call_count 0, which made no model call")
			}
		}
	}
}

func (v *validator) observation(path string, value any, calls []string) {
	o, ok := v.object(path, value, "results")
	if !ok {
		return
	}
	results, _ := v.list(path, o, "results", true)
	for i, item := range results {
		at := fmt.Sprintf("%s.results[%d]", path, i)
		r, ok := v.object(at, item, "source_call_id", "content", "subagent_trajectory_ref", "extra")
		if !ok {
			continue
		}
		if id, ok := v.str(at, r, "source_call_id", false); ok && !slices.Contains(calls, id) {
			v.failf(at+".source_call_id", "is %q, which is no tool call of this step", id)
		}
		if content, ok := v.field(at, r, "content", false); ok {
			v.content(at+".content", content)
		}
		v.extra(at, r)
		refs, _ := v.list(at, r, "subagent_trajectory_ref", false)
		for j, ref := range refs {
			refAt := fmt.Sprintf("%s.subagent_trajectory_ref[%d]", at, j)
			f, ok := v.object(refAt, ref, "trajectory_id", "trajectory_path", "session_id", "extra")
			if !ok {
				continue
			}
			_, hasID := v.str(refAt, f, "trajectory_id", false)
			_, hasPath := v.str(refAt, f, "trajectory_path", false)
			v.str(refAt, f, "session_id", false)
			v.extra(refAt, f)
			if !hasID && !hasPath {
				v.failf(refAt, "must set trajectory_id or trajectory_path")
			}
		}
	}
}
