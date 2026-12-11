import datetime

from google.protobuf import struct_pb2 as _struct_pb2
from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class TrajectoryStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    TRAJECTORY_STATUS_UNSPECIFIED: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_PENDING: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_RUNNING: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_COMPLETED: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_TRUNCATED: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_INFRA_FAILED: _ClassVar[TrajectoryStatus]
    TRAJECTORY_STATUS_CANCELLED: _ClassVar[TrajectoryStatus]

class StepSource(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    STEP_SOURCE_UNSPECIFIED: _ClassVar[StepSource]
    STEP_SOURCE_SYSTEM: _ClassVar[StepSource]
    STEP_SOURCE_USER: _ClassVar[StepSource]
    STEP_SOURCE_AGENT: _ClassVar[StepSource]
TRAJECTORY_STATUS_UNSPECIFIED: TrajectoryStatus
TRAJECTORY_STATUS_PENDING: TrajectoryStatus
TRAJECTORY_STATUS_RUNNING: TrajectoryStatus
TRAJECTORY_STATUS_COMPLETED: TrajectoryStatus
TRAJECTORY_STATUS_TRUNCATED: TrajectoryStatus
TRAJECTORY_STATUS_INFRA_FAILED: TrajectoryStatus
TRAJECTORY_STATUS_CANCELLED: TrajectoryStatus
STEP_SOURCE_UNSPECIFIED: StepSource
STEP_SOURCE_SYSTEM: StepSource
STEP_SOURCE_USER: StepSource
STEP_SOURCE_AGENT: StepSource

class ImageSource(_message.Message):
    __slots__ = ("media_type", "path")
    MEDIA_TYPE_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    media_type: str
    path: str
    def __init__(self, media_type: _Optional[str] = ..., path: _Optional[str] = ...) -> None: ...

class AudioSource(_message.Message):
    __slots__ = ("media_type", "path", "duration_sec")
    MEDIA_TYPE_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    DURATION_SEC_FIELD_NUMBER: _ClassVar[int]
    media_type: str
    path: str
    duration_sec: float
    def __init__(self, media_type: _Optional[str] = ..., path: _Optional[str] = ..., duration_sec: _Optional[float] = ...) -> None: ...

class ContentPart(_message.Message):
    __slots__ = ("text", "image", "audio")
    TEXT_FIELD_NUMBER: _ClassVar[int]
    IMAGE_FIELD_NUMBER: _ClassVar[int]
    AUDIO_FIELD_NUMBER: _ClassVar[int]
    text: str
    image: ImageSource
    audio: AudioSource
    def __init__(self, text: _Optional[str] = ..., image: _Optional[_Union[ImageSource, _Mapping]] = ..., audio: _Optional[_Union[AudioSource, _Mapping]] = ...) -> None: ...

class Content(_message.Message):
    __slots__ = ("text", "parts")
    TEXT_FIELD_NUMBER: _ClassVar[int]
    PARTS_FIELD_NUMBER: _ClassVar[int]
    text: str
    parts: _containers.RepeatedCompositeFieldContainer[ContentPart]
    def __init__(self, text: _Optional[str] = ..., parts: _Optional[_Iterable[_Union[ContentPart, _Mapping]]] = ...) -> None: ...

class ToolCall(_message.Message):
    __slots__ = ("tool_call_id", "function_name", "arguments", "extra")
    TOOL_CALL_ID_FIELD_NUMBER: _ClassVar[int]
    FUNCTION_NAME_FIELD_NUMBER: _ClassVar[int]
    ARGUMENTS_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    tool_call_id: str
    function_name: str
    arguments: _struct_pb2.Struct
    extra: _struct_pb2.Struct
    def __init__(self, tool_call_id: _Optional[str] = ..., function_name: _Optional[str] = ..., arguments: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class SubagentTrajectoryRef(_message.Message):
    __slots__ = ("trajectory_id", "trajectory_path", "session_id", "extra")
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_PATH_FIELD_NUMBER: _ClassVar[int]
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    trajectory_id: str
    trajectory_path: str
    session_id: str
    extra: _struct_pb2.Struct
    def __init__(self, trajectory_id: _Optional[str] = ..., trajectory_path: _Optional[str] = ..., session_id: _Optional[str] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class ObservationResult(_message.Message):
    __slots__ = ("source_call_id", "content", "subagent_trajectory_ref", "extra")
    SOURCE_CALL_ID_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    SUBAGENT_TRAJECTORY_REF_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    source_call_id: str
    content: Content
    subagent_trajectory_ref: _containers.RepeatedCompositeFieldContainer[SubagentTrajectoryRef]
    extra: _struct_pb2.Struct
    def __init__(self, source_call_id: _Optional[str] = ..., content: _Optional[_Union[Content, _Mapping]] = ..., subagent_trajectory_ref: _Optional[_Iterable[_Union[SubagentTrajectoryRef, _Mapping]]] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class Metrics(_message.Message):
    __slots__ = ("prompt_tokens", "completion_tokens", "cached_tokens", "cost_usd", "completion_token_ids", "logprobs", "extra")
    PROMPT_TOKENS_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_TOKENS_FIELD_NUMBER: _ClassVar[int]
    CACHED_TOKENS_FIELD_NUMBER: _ClassVar[int]
    COST_USD_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_TOKEN_IDS_FIELD_NUMBER: _ClassVar[int]
    LOGPROBS_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    prompt_tokens: int
    completion_tokens: int
    cached_tokens: int
    cost_usd: float
    completion_token_ids: _containers.RepeatedScalarFieldContainer[int]
    logprobs: _containers.RepeatedScalarFieldContainer[float]
    extra: _struct_pb2.Struct
    def __init__(self, prompt_tokens: _Optional[int] = ..., completion_tokens: _Optional[int] = ..., cached_tokens: _Optional[int] = ..., cost_usd: _Optional[float] = ..., completion_token_ids: _Optional[_Iterable[int]] = ..., logprobs: _Optional[_Iterable[float]] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class Step(_message.Message):
    __slots__ = ("step_id", "timestamp", "source", "message", "model_name", "reasoning_effort_label", "reasoning_effort_score", "reasoning_content", "tool_calls", "metrics", "llm_call_count", "is_copied_context", "extra", "policy_version", "reward", "done", "prompt_prefix_len", "prompt_suffix_token_ids")
    STEP_ID_FIELD_NUMBER: _ClassVar[int]
    TIMESTAMP_FIELD_NUMBER: _ClassVar[int]
    SOURCE_FIELD_NUMBER: _ClassVar[int]
    MESSAGE_FIELD_NUMBER: _ClassVar[int]
    MODEL_NAME_FIELD_NUMBER: _ClassVar[int]
    REASONING_EFFORT_LABEL_FIELD_NUMBER: _ClassVar[int]
    REASONING_EFFORT_SCORE_FIELD_NUMBER: _ClassVar[int]
    REASONING_CONTENT_FIELD_NUMBER: _ClassVar[int]
    TOOL_CALLS_FIELD_NUMBER: _ClassVar[int]
    METRICS_FIELD_NUMBER: _ClassVar[int]
    LLM_CALL_COUNT_FIELD_NUMBER: _ClassVar[int]
    IS_COPIED_CONTEXT_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    REWARD_FIELD_NUMBER: _ClassVar[int]
    DONE_FIELD_NUMBER: _ClassVar[int]
    PROMPT_PREFIX_LEN_FIELD_NUMBER: _ClassVar[int]
    PROMPT_SUFFIX_TOKEN_IDS_FIELD_NUMBER: _ClassVar[int]
    step_id: int
    timestamp: _timestamp_pb2.Timestamp
    source: StepSource
    message: Content
    model_name: str
    reasoning_effort_label: str
    reasoning_effort_score: float
    reasoning_content: str
    tool_calls: _containers.RepeatedCompositeFieldContainer[ToolCall]
    metrics: Metrics
    llm_call_count: int
    is_copied_context: bool
    extra: _struct_pb2.Struct
    policy_version: str
    reward: float
    done: bool
    prompt_prefix_len: int
    prompt_suffix_token_ids: _containers.RepeatedScalarFieldContainer[int]
    def __init__(self, step_id: _Optional[int] = ..., timestamp: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., source: _Optional[_Union[StepSource, str]] = ..., message: _Optional[_Union[Content, _Mapping]] = ..., model_name: _Optional[str] = ..., reasoning_effort_label: _Optional[str] = ..., reasoning_effort_score: _Optional[float] = ..., reasoning_content: _Optional[str] = ..., tool_calls: _Optional[_Iterable[_Union[ToolCall, _Mapping]]] = ..., metrics: _Optional[_Union[Metrics, _Mapping]] = ..., llm_call_count: _Optional[int] = ..., is_copied_context: bool = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., policy_version: _Optional[str] = ..., reward: _Optional[float] = ..., done: bool = ..., prompt_prefix_len: _Optional[int] = ..., prompt_suffix_token_ids: _Optional[_Iterable[int]] = ...) -> None: ...

class Turn(_message.Message):
    __slots__ = ("index", "results", "steps", "create_time")
    INDEX_FIELD_NUMBER: _ClassVar[int]
    RESULTS_FIELD_NUMBER: _ClassVar[int]
    STEPS_FIELD_NUMBER: _ClassVar[int]
    CREATE_TIME_FIELD_NUMBER: _ClassVar[int]
    index: int
    results: _containers.RepeatedCompositeFieldContainer[ObservationResult]
    steps: _containers.RepeatedCompositeFieldContainer[Step]
    create_time: _timestamp_pb2.Timestamp
    def __init__(self, index: _Optional[int] = ..., results: _Optional[_Iterable[_Union[ObservationResult, _Mapping]]] = ..., steps: _Optional[_Iterable[_Union[Step, _Mapping]]] = ..., create_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class Agent(_message.Message):
    __slots__ = ("name", "version", "model_name", "tool_definitions", "extra")
    NAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    MODEL_NAME_FIELD_NUMBER: _ClassVar[int]
    TOOL_DEFINITIONS_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    name: str
    version: str
    model_name: str
    tool_definitions: _containers.RepeatedCompositeFieldContainer[_struct_pb2.Struct]
    extra: _struct_pb2.Struct
    def __init__(self, name: _Optional[str] = ..., version: _Optional[str] = ..., model_name: _Optional[str] = ..., tool_definitions: _Optional[_Iterable[_Union[_struct_pb2.Struct, _Mapping]]] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class TrajectoryDescription(_message.Message):
    __slots__ = ("session_id", "sample_key", "task_id", "group_id", "group_index", "attempt", "labels", "continued_trajectory_ref", "agent", "notes", "extra")
    class LabelsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    SESSION_ID_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEY_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_INDEX_FIELD_NUMBER: _ClassVar[int]
    ATTEMPT_FIELD_NUMBER: _ClassVar[int]
    LABELS_FIELD_NUMBER: _ClassVar[int]
    CONTINUED_TRAJECTORY_REF_FIELD_NUMBER: _ClassVar[int]
    AGENT_FIELD_NUMBER: _ClassVar[int]
    NOTES_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    session_id: str
    sample_key: str
    task_id: str
    group_id: str
    group_index: int
    attempt: int
    labels: _containers.ScalarMap[str, str]
    continued_trajectory_ref: str
    agent: Agent
    notes: str
    extra: _struct_pb2.Struct
    def __init__(self, session_id: _Optional[str] = ..., sample_key: _Optional[str] = ..., task_id: _Optional[str] = ..., group_id: _Optional[str] = ..., group_index: _Optional[int] = ..., attempt: _Optional[int] = ..., labels: _Optional[_Mapping[str, str]] = ..., continued_trajectory_ref: _Optional[str] = ..., agent: _Optional[_Union[Agent, _Mapping]] = ..., notes: _Optional[str] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class Checkpoint(_message.Message):
    __slots__ = ("num_turns", "reference", "create_time")
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    REFERENCE_FIELD_NUMBER: _ClassVar[int]
    CREATE_TIME_FIELD_NUMBER: _ClassVar[int]
    num_turns: int
    reference: str
    create_time: _timestamp_pb2.Timestamp
    def __init__(self, num_turns: _Optional[int] = ..., reference: _Optional[str] = ..., create_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class TrajectorySummary(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "description", "status", "total_reward", "outcome", "num_turns", "num_steps", "first_policy_version", "last_policy_version", "mixed_policy_versions", "takeovers", "checkpoints", "metrics", "create_time", "update_time", "finish_time")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    TOTAL_REWARD_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    NUM_STEPS_FIELD_NUMBER: _ClassVar[int]
    FIRST_POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    LAST_POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    MIXED_POLICY_VERSIONS_FIELD_NUMBER: _ClassVar[int]
    TAKEOVERS_FIELD_NUMBER: _ClassVar[int]
    CHECKPOINTS_FIELD_NUMBER: _ClassVar[int]
    METRICS_FIELD_NUMBER: _ClassVar[int]
    CREATE_TIME_FIELD_NUMBER: _ClassVar[int]
    UPDATE_TIME_FIELD_NUMBER: _ClassVar[int]
    FINISH_TIME_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    description: TrajectoryDescription
    status: TrajectoryStatus
    total_reward: float
    outcome: str
    num_turns: int
    num_steps: int
    first_policy_version: str
    last_policy_version: str
    mixed_policy_versions: bool
    takeovers: int
    checkpoints: _containers.RepeatedCompositeFieldContainer[Checkpoint]
    metrics: _struct_pb2.Struct
    create_time: _timestamp_pb2.Timestamp
    update_time: _timestamp_pb2.Timestamp
    finish_time: _timestamp_pb2.Timestamp
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., description: _Optional[_Union[TrajectoryDescription, _Mapping]] = ..., status: _Optional[_Union[TrajectoryStatus, str]] = ..., total_reward: _Optional[float] = ..., outcome: _Optional[str] = ..., num_turns: _Optional[int] = ..., num_steps: _Optional[int] = ..., first_policy_version: _Optional[str] = ..., last_policy_version: _Optional[str] = ..., mixed_policy_versions: bool = ..., takeovers: _Optional[int] = ..., checkpoints: _Optional[_Iterable[_Union[Checkpoint, _Mapping]]] = ..., metrics: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., create_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., update_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., finish_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class RegisterTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "description")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    description: TrajectoryDescription
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., description: _Optional[_Union[TrajectoryDescription, _Mapping]] = ...) -> None: ...

class RegisterTrajectoryResponse(_message.Message):
    __slots__ = ("summary",)
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ...) -> None: ...

class OpenTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "description")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    DESCRIPTION_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    description: TrajectoryDescription
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., description: _Optional[_Union[TrajectoryDescription, _Mapping]] = ...) -> None: ...

class OpenTrajectoryResponse(_message.Message):
    __slots__ = ("write_token", "summary")
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    write_token: str
    summary: TrajectorySummary
    def __init__(self, write_token: _Optional[str] = ..., summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ...) -> None: ...

class AppendTurnRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "write_token", "turn")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    TURN_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    write_token: str
    turn: Turn
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., write_token: _Optional[str] = ..., turn: _Optional[_Union[Turn, _Mapping]] = ...) -> None: ...

class AppendTurnResponse(_message.Message):
    __slots__ = ("num_turns",)
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    num_turns: int
    def __init__(self, num_turns: _Optional[int] = ...) -> None: ...

class TruncateTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "write_token", "num_turns_to_keep")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    NUM_TURNS_TO_KEEP_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    write_token: str
    num_turns_to_keep: int
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., write_token: _Optional[str] = ..., num_turns_to_keep: _Optional[int] = ...) -> None: ...

class TruncateTrajectoryResponse(_message.Message):
    __slots__ = ("num_turns",)
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    num_turns: int
    def __init__(self, num_turns: _Optional[int] = ...) -> None: ...

class RecordCheckpointRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "write_token", "num_turns", "reference")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    REFERENCE_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    write_token: str
    num_turns: int
    reference: str
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., write_token: _Optional[str] = ..., num_turns: _Optional[int] = ..., reference: _Optional[str] = ...) -> None: ...

class RecordCheckpointResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class FinishTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "write_token", "status", "total_reward", "outcome", "extra")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    TOTAL_REWARD_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    write_token: str
    status: TrajectoryStatus
    total_reward: float
    outcome: str
    extra: _struct_pb2.Struct
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., write_token: _Optional[str] = ..., status: _Optional[_Union[TrajectoryStatus, str]] = ..., total_reward: _Optional[float] = ..., outcome: _Optional[str] = ..., extra: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class FinishTrajectoryResponse(_message.Message):
    __slots__ = ("summary", "already_finished")
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    ALREADY_FINISHED_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    already_finished: bool
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ..., already_finished: bool = ...) -> None: ...

class UpdateMetricsRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "metrics")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    METRICS_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    metrics: _struct_pb2.Struct
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., metrics: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ...) -> None: ...

class UpdateMetricsResponse(_message.Message):
    __slots__ = ("summary",)
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ...) -> None: ...

class GetTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "from_turn", "summary_only", "include_details")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    FROM_TURN_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_ONLY_FIELD_NUMBER: _ClassVar[int]
    INCLUDE_DETAILS_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    from_turn: int
    summary_only: bool
    include_details: bool
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., from_turn: _Optional[int] = ..., summary_only: bool = ..., include_details: bool = ...) -> None: ...

class GetTrajectoryResponse(_message.Message):
    __slots__ = ("summary", "turn")
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    TURN_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    turn: Turn
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ..., turn: _Optional[_Union[Turn, _Mapping]] = ...) -> None: ...

class GetSummariesRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_ids", "sample_keys", "statuses", "include_details")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_IDS_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEYS_FIELD_NUMBER: _ClassVar[int]
    STATUSES_FIELD_NUMBER: _ClassVar[int]
    INCLUDE_DETAILS_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_ids: _containers.RepeatedScalarFieldContainer[str]
    sample_keys: _containers.RepeatedScalarFieldContainer[str]
    statuses: _containers.RepeatedScalarFieldContainer[TrajectoryStatus]
    include_details: bool
    def __init__(self, run_id: _Optional[str] = ..., trajectory_ids: _Optional[_Iterable[str]] = ..., sample_keys: _Optional[_Iterable[str]] = ..., statuses: _Optional[_Iterable[_Union[TrajectoryStatus, str]]] = ..., include_details: bool = ...) -> None: ...

class GetSummariesResponse(_message.Message):
    __slots__ = ("summaries", "missing_trajectory_ids", "missing_sample_keys")
    SUMMARIES_FIELD_NUMBER: _ClassVar[int]
    MISSING_TRAJECTORY_IDS_FIELD_NUMBER: _ClassVar[int]
    MISSING_SAMPLE_KEYS_FIELD_NUMBER: _ClassVar[int]
    summaries: _containers.RepeatedCompositeFieldContainer[TrajectorySummary]
    missing_trajectory_ids: _containers.RepeatedScalarFieldContainer[str]
    missing_sample_keys: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, summaries: _Optional[_Iterable[_Union[TrajectorySummary, _Mapping]]] = ..., missing_trajectory_ids: _Optional[_Iterable[str]] = ..., missing_sample_keys: _Optional[_Iterable[str]] = ...) -> None: ...

class ListTrajectoriesRequest(_message.Message):
    __slots__ = ("run_id", "task_id", "group_id", "statuses", "labels", "page_size", "page_token")
    class LabelsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    STATUSES_FIELD_NUMBER: _ClassVar[int]
    LABELS_FIELD_NUMBER: _ClassVar[int]
    PAGE_SIZE_FIELD_NUMBER: _ClassVar[int]
    PAGE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    task_id: str
    group_id: str
    statuses: _containers.RepeatedScalarFieldContainer[TrajectoryStatus]
    labels: _containers.ScalarMap[str, str]
    page_size: int
    page_token: str
    def __init__(self, run_id: _Optional[str] = ..., task_id: _Optional[str] = ..., group_id: _Optional[str] = ..., statuses: _Optional[_Iterable[_Union[TrajectoryStatus, str]]] = ..., labels: _Optional[_Mapping[str, str]] = ..., page_size: _Optional[int] = ..., page_token: _Optional[str] = ...) -> None: ...

class ListTrajectoriesResponse(_message.Message):
    __slots__ = ("summaries", "next_page_token")
    SUMMARIES_FIELD_NUMBER: _ClassVar[int]
    NEXT_PAGE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    summaries: _containers.RepeatedCompositeFieldContainer[TrajectorySummary]
    next_page_token: str
    def __init__(self, summaries: _Optional[_Iterable[_Union[TrajectorySummary, _Mapping]]] = ..., next_page_token: _Optional[str] = ...) -> None: ...
