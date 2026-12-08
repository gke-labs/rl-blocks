import datetime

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
TRAJECTORY_STATUS_UNSPECIFIED: TrajectoryStatus
TRAJECTORY_STATUS_PENDING: TrajectoryStatus
TRAJECTORY_STATUS_RUNNING: TrajectoryStatus
TRAJECTORY_STATUS_COMPLETED: TrajectoryStatus
TRAJECTORY_STATUS_TRUNCATED: TrajectoryStatus
TRAJECTORY_STATUS_INFRA_FAILED: TrajectoryStatus
TRAJECTORY_STATUS_CANCELLED: TrajectoryStatus

class ToolCall(_message.Message):
    __slots__ = ("id", "name", "arguments")
    ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    ARGUMENTS_FIELD_NUMBER: _ClassVar[int]
    id: str
    name: str
    arguments: str
    def __init__(self, id: _Optional[str] = ..., name: _Optional[str] = ..., arguments: _Optional[str] = ...) -> None: ...

class Message(_message.Message):
    __slots__ = ("role", "content", "tool_calls", "tool_call_id", "name")
    ROLE_FIELD_NUMBER: _ClassVar[int]
    CONTENT_FIELD_NUMBER: _ClassVar[int]
    TOOL_CALLS_FIELD_NUMBER: _ClassVar[int]
    TOOL_CALL_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    role: str
    content: str
    tool_calls: _containers.RepeatedCompositeFieldContainer[ToolCall]
    tool_call_id: str
    name: str
    def __init__(self, role: _Optional[str] = ..., content: _Optional[str] = ..., tool_calls: _Optional[_Iterable[_Union[ToolCall, _Mapping]]] = ..., tool_call_id: _Optional[str] = ..., name: _Optional[str] = ...) -> None: ...

class Usage(_message.Message):
    __slots__ = ("prompt_tokens", "completion_tokens", "latency_ms")
    PROMPT_TOKENS_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_TOKENS_FIELD_NUMBER: _ClassVar[int]
    LATENCY_MS_FIELD_NUMBER: _ClassVar[int]
    prompt_tokens: int
    completion_tokens: int
    latency_ms: int
    def __init__(self, prompt_tokens: _Optional[int] = ..., completion_tokens: _Optional[int] = ..., latency_ms: _Optional[int] = ...) -> None: ...

class TokenRecord(_message.Message):
    __slots__ = ("input_prefix_len", "input_token_ids", "output_token_ids", "output_logprobs")
    INPUT_PREFIX_LEN_FIELD_NUMBER: _ClassVar[int]
    INPUT_TOKEN_IDS_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_TOKEN_IDS_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_LOGPROBS_FIELD_NUMBER: _ClassVar[int]
    input_prefix_len: int
    input_token_ids: _containers.RepeatedScalarFieldContainer[int]
    output_token_ids: _containers.RepeatedScalarFieldContainer[int]
    output_logprobs: _containers.RepeatedScalarFieldContainer[float]
    def __init__(self, input_prefix_len: _Optional[int] = ..., input_token_ids: _Optional[_Iterable[int]] = ..., output_token_ids: _Optional[_Iterable[int]] = ..., output_logprobs: _Optional[_Iterable[float]] = ...) -> None: ...

class Turn(_message.Message):
    __slots__ = ("index", "input_messages", "output", "model", "usage", "error", "tokens", "policy_version", "extra", "create_time")
    class ExtraEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: bytes
        def __init__(self, key: _Optional[str] = ..., value: _Optional[bytes] = ...) -> None: ...
    INDEX_FIELD_NUMBER: _ClassVar[int]
    INPUT_MESSAGES_FIELD_NUMBER: _ClassVar[int]
    OUTPUT_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    USAGE_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    TOKENS_FIELD_NUMBER: _ClassVar[int]
    POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    CREATE_TIME_FIELD_NUMBER: _ClassVar[int]
    index: int
    input_messages: _containers.RepeatedCompositeFieldContainer[Message]
    output: Message
    model: str
    usage: Usage
    error: str
    tokens: TokenRecord
    policy_version: str
    extra: _containers.ScalarMap[str, bytes]
    create_time: _timestamp_pb2.Timestamp
    def __init__(self, index: _Optional[int] = ..., input_messages: _Optional[_Iterable[_Union[Message, _Mapping]]] = ..., output: _Optional[_Union[Message, _Mapping]] = ..., model: _Optional[str] = ..., usage: _Optional[_Union[Usage, _Mapping]] = ..., error: _Optional[str] = ..., tokens: _Optional[_Union[TokenRecord, _Mapping]] = ..., policy_version: _Optional[str] = ..., extra: _Optional[_Mapping[str, bytes]] = ..., create_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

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
    __slots__ = ("run_id", "trajectory_id", "sample_key", "task_id", "group_id", "labels", "status", "score", "outcome", "num_turns", "first_policy_version", "last_policy_version", "mixed_policy_versions", "takeovers", "checkpoints", "extra", "create_time", "update_time", "finish_time")
    class LabelsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    class ExtraEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: bytes
        def __init__(self, key: _Optional[str] = ..., value: _Optional[bytes] = ...) -> None: ...
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEY_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    LABELS_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    SCORE_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    NUM_TURNS_FIELD_NUMBER: _ClassVar[int]
    FIRST_POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    LAST_POLICY_VERSION_FIELD_NUMBER: _ClassVar[int]
    MIXED_POLICY_VERSIONS_FIELD_NUMBER: _ClassVar[int]
    TAKEOVERS_FIELD_NUMBER: _ClassVar[int]
    CHECKPOINTS_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    CREATE_TIME_FIELD_NUMBER: _ClassVar[int]
    UPDATE_TIME_FIELD_NUMBER: _ClassVar[int]
    FINISH_TIME_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    sample_key: str
    task_id: str
    group_id: str
    labels: _containers.ScalarMap[str, str]
    status: TrajectoryStatus
    score: float
    outcome: str
    num_turns: int
    first_policy_version: str
    last_policy_version: str
    mixed_policy_versions: bool
    takeovers: int
    checkpoints: _containers.RepeatedCompositeFieldContainer[Checkpoint]
    extra: _containers.ScalarMap[str, bytes]
    create_time: _timestamp_pb2.Timestamp
    update_time: _timestamp_pb2.Timestamp
    finish_time: _timestamp_pb2.Timestamp
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., sample_key: _Optional[str] = ..., task_id: _Optional[str] = ..., group_id: _Optional[str] = ..., labels: _Optional[_Mapping[str, str]] = ..., status: _Optional[_Union[TrajectoryStatus, str]] = ..., score: _Optional[float] = ..., outcome: _Optional[str] = ..., num_turns: _Optional[int] = ..., first_policy_version: _Optional[str] = ..., last_policy_version: _Optional[str] = ..., mixed_policy_versions: bool = ..., takeovers: _Optional[int] = ..., checkpoints: _Optional[_Iterable[_Union[Checkpoint, _Mapping]]] = ..., extra: _Optional[_Mapping[str, bytes]] = ..., create_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., update_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., finish_time: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class RegisterTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "sample_key", "task_id", "group_id", "labels")
    class LabelsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEY_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    LABELS_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    sample_key: str
    task_id: str
    group_id: str
    labels: _containers.ScalarMap[str, str]
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., sample_key: _Optional[str] = ..., task_id: _Optional[str] = ..., group_id: _Optional[str] = ..., labels: _Optional[_Mapping[str, str]] = ...) -> None: ...

class RegisterTrajectoryResponse(_message.Message):
    __slots__ = ("summary",)
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ...) -> None: ...

class OpenTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "sample_key", "task_id", "group_id", "labels")
    class LabelsEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEY_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    GROUP_ID_FIELD_NUMBER: _ClassVar[int]
    LABELS_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    sample_key: str
    task_id: str
    group_id: str
    labels: _containers.ScalarMap[str, str]
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., sample_key: _Optional[str] = ..., task_id: _Optional[str] = ..., group_id: _Optional[str] = ..., labels: _Optional[_Mapping[str, str]] = ...) -> None: ...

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
    __slots__ = ("run_id", "trajectory_id", "write_token", "status", "score", "outcome", "extra")
    class ExtraEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: bytes
        def __init__(self, key: _Optional[str] = ..., value: _Optional[bytes] = ...) -> None: ...
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    WRITE_TOKEN_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    SCORE_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    EXTRA_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    write_token: str
    status: TrajectoryStatus
    score: float
    outcome: str
    extra: _containers.ScalarMap[str, bytes]
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., write_token: _Optional[str] = ..., status: _Optional[_Union[TrajectoryStatus, str]] = ..., score: _Optional[float] = ..., outcome: _Optional[str] = ..., extra: _Optional[_Mapping[str, bytes]] = ...) -> None: ...

class FinishTrajectoryResponse(_message.Message):
    __slots__ = ("summary", "already_finished")
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    ALREADY_FINISHED_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    already_finished: bool
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ..., already_finished: bool = ...) -> None: ...

class GetTrajectoryRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_id", "from_turn", "summary_only", "include_extra")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_ID_FIELD_NUMBER: _ClassVar[int]
    FROM_TURN_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_ONLY_FIELD_NUMBER: _ClassVar[int]
    INCLUDE_EXTRA_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_id: str
    from_turn: int
    summary_only: bool
    include_extra: bool
    def __init__(self, run_id: _Optional[str] = ..., trajectory_id: _Optional[str] = ..., from_turn: _Optional[int] = ..., summary_only: bool = ..., include_extra: bool = ...) -> None: ...

class GetTrajectoryResponse(_message.Message):
    __slots__ = ("summary", "turn")
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    TURN_FIELD_NUMBER: _ClassVar[int]
    summary: TrajectorySummary
    turn: Turn
    def __init__(self, summary: _Optional[_Union[TrajectorySummary, _Mapping]] = ..., turn: _Optional[_Union[Turn, _Mapping]] = ...) -> None: ...

class GetSummariesRequest(_message.Message):
    __slots__ = ("run_id", "trajectory_ids", "sample_keys", "statuses", "include_extra")
    RUN_ID_FIELD_NUMBER: _ClassVar[int]
    TRAJECTORY_IDS_FIELD_NUMBER: _ClassVar[int]
    SAMPLE_KEYS_FIELD_NUMBER: _ClassVar[int]
    STATUSES_FIELD_NUMBER: _ClassVar[int]
    INCLUDE_EXTRA_FIELD_NUMBER: _ClassVar[int]
    run_id: str
    trajectory_ids: _containers.RepeatedScalarFieldContainer[str]
    sample_keys: _containers.RepeatedScalarFieldContainer[str]
    statuses: _containers.RepeatedScalarFieldContainer[TrajectoryStatus]
    include_extra: bool
    def __init__(self, run_id: _Optional[str] = ..., trajectory_ids: _Optional[_Iterable[str]] = ..., sample_keys: _Optional[_Iterable[str]] = ..., statuses: _Optional[_Iterable[_Union[TrajectoryStatus, str]]] = ..., include_extra: bool = ...) -> None: ...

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
