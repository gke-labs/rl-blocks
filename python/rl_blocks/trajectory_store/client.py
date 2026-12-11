# Copyright 2026 Google LLC
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

"""Thin client for the rl-blocks Trajectory Store.

Every method maps to one call of the TrajectoryStore gRPC service and returns its
protobuf messages unchanged. ``TrajectoryWriter`` only remembers the write token that
``open`` returned, so that a caller appends turns without passing it around.
"""

from __future__ import annotations

from typing import Any, Iterable, Mapping, Sequence

import grpc
from google.protobuf import struct_pb2

from rl_blocks.trajectory_store.v1alpha1 import trajectory_store_pb2 as pb
from rl_blocks.trajectory_store.v1alpha1 import trajectory_store_pb2_grpc as pb_grpc

_MAX_MESSAGE_BYTES = 64 << 20


class StaleWriterError(Exception):
    """The call ended with ABORTED: the write token is not the current one. Stop writing."""


class FinishedError(Exception):
    """The trajectory is finished and can only be read."""


def _translate(err: grpc.RpcError) -> Exception:
    if err.code() == grpc.StatusCode.ABORTED:
        return StaleWriterError(err.details())
    if err.code() == grpc.StatusCode.FAILED_PRECONDITION:
        return FinishedError(err.details())
    return err


def to_struct(value: Mapping[str, Any] | struct_pb2.Struct | None) -> struct_pb2.Struct | None:
    """Turns a dict of JSON values into the ``Struct`` that ``extra`` fields and metrics take."""
    if value is None or isinstance(value, struct_pb2.Struct):
        return value
    out = struct_pb2.Struct()
    out.update(value)
    return out


def describe(
    *,
    session_id: str = "",
    sample_key: str = "",
    task_id: str = "",
    group_id: str = "",
    group_index: int | None = None,
    attempt: int = 0,
    labels: Mapping[str, str] | None = None,
    continued_trajectory_ref: str = "",
    agent: pb.Agent | None = None,
    notes: str = "",
    extra: Mapping[str, Any] | struct_pb2.Struct | None = None,
) -> pb.TrajectoryDescription:
    """Builds the description that ``register`` and ``open`` take. A field that is left out is not changed."""
    d = pb.TrajectoryDescription(
        session_id=session_id, sample_key=sample_key, task_id=task_id, group_id=group_id, attempt=attempt, labels=labels,
        continued_trajectory_ref=continued_trajectory_ref, agent=agent, notes=notes, extra=to_struct(extra),
    )
    if group_index is not None:
        d.group_index = group_index
    return d


def _description(description: pb.TrajectoryDescription | None, fields: dict) -> pb.TrajectoryDescription:
    # None means "not given" for every field of describe.
    fields = {k: v for k, v in fields.items() if v is not None}
    if description is None:
        return describe(**fields)
    if fields:
        raise TypeError(f"pass a description or its fields as keyword arguments, not both: got {sorted(fields)} with a description")
    return description


class TrajectoryStoreClient:
    """Client for one trajectory store address, for example ``"trajectory-store:9090"``."""

    def __init__(
        self,
        target: str,
        *,
        channel: grpc.Channel | None = None,
        timeout: float | None = 30.0,
        read_timeout: float | None = 300.0,
    ):
        """``timeout`` bounds each call. ``read_timeout`` bounds the whole stream of ``get``."""
        self._channel = channel or grpc.insecure_channel(
            target,
            options=[
                ("grpc.max_send_message_length", _MAX_MESSAGE_BYTES),
                ("grpc.max_receive_message_length", _MAX_MESSAGE_BYTES),
            ],
        )
        self._stub = pb_grpc.TrajectoryStoreStub(self._channel)
        self._timeout = timeout
        self._read_timeout = read_timeout

    def close(self) -> None:
        self._channel.close()

    def __enter__(self) -> "TrajectoryStoreClient":
        return self

    def __exit__(self, *exc) -> None:
        self.close()

    # Describing and owning a trajectory.

    def register(
        self, run_id: str, trajectory_id: str, description: pb.TrajectoryDescription | None = None, **fields
    ) -> pb.TrajectorySummary:
        """Sets the description of a trajectory. Needs no write token.

        Pass a ``TrajectoryDescription``, or its fields as keyword arguments, which ``describe`` lists.
        Passing both raises ``TypeError``.
        """
        req = pb.RegisterTrajectoryRequest(
            run_id=run_id, trajectory_id=trajectory_id, description=_description(description, fields)
        )
        return self._stub.RegisterTrajectory(req, timeout=self._timeout).summary

    def open(
        self, run_id: str, trajectory_id: str, description: pb.TrajectoryDescription | None = None, **fields
    ) -> "TrajectoryWriter":
        """Becomes the writer of a trajectory. Any earlier writer can no longer add turns.

        The description is given as for ``register``.
        """
        req = pb.OpenTrajectoryRequest(
            run_id=run_id, trajectory_id=trajectory_id, description=_description(description, fields)
        )
        resp = self._stub.OpenTrajectory(req, timeout=self._timeout)
        # An empty token means the trajectory is finished and has no writer.
        return TrajectoryWriter(self, run_id, trajectory_id, resp.write_token or None, resp.summary)

    def finish(
        self,
        run_id: str,
        trajectory_id: str,
        status: "pb.TrajectoryStatus",
        *,
        total_reward: float | None = None,
        outcome: str = "",
        extra: Mapping[str, Any] | struct_pb2.Struct | None = None,
        write_token: str | None = None,
    ) -> pb.FinishTrajectoryResponse:
        """Closes a trajectory. The owner of an episode can do this without a write token.

        The first finish wins. The response's ``already_finished`` is true when the
        trajectory was already finished with this status and nothing changed. A
        different status raises ``FinishedError``. Each key of ``extra`` is set in the
        extra data of the trajectory.
        """
        req = pb.FinishTrajectoryRequest(
            run_id=run_id, trajectory_id=trajectory_id, status=status, outcome=outcome, extra=to_struct(extra),
            write_token=write_token or "",
        )
        if total_reward is not None:
            req.total_reward = total_reward
        try:
            return self._stub.FinishTrajectory(req, timeout=self._timeout)
        except grpc.RpcError as err:
            raise _translate(err) from err

    def record_checkpoint(
        self, run_id: str, trajectory_id: str, num_turns: int, reference: str, *, write_token: str | None = None
    ) -> None:
        """Notes that a snapshot kept outside the store matches the state after ``num_turns`` turns."""
        req = pb.RecordCheckpointRequest(
            run_id=run_id, trajectory_id=trajectory_id, num_turns=num_turns, reference=reference,
            write_token=write_token or "",
        )
        try:
            self._stub.RecordCheckpoint(req, timeout=self._timeout)
        except grpc.RpcError as err:
            raise _translate(err) from err

    def update_metrics(
        self, run_id: str, trajectory_id: str, metrics: Mapping[str, Any] | struct_pb2.Struct
    ) -> pb.TrajectorySummary:
        """Sets keys of the metrics of a trajectory, also of a finished one. Needs no write token."""
        req = pb.UpdateMetricsRequest(run_id=run_id, trajectory_id=trajectory_id, metrics=to_struct(metrics))
        return self._stub.UpdateMetrics(req, timeout=self._timeout).summary

    # Reading.

    def get(
        self,
        run_id: str,
        trajectory_id: str,
        *,
        from_turn: int = 0,
        summary_only: bool = False,
        include_details: bool = False,
    ) -> tuple[pb.TrajectorySummary, list[pb.Turn]]:
        """Returns the summary and the turns of one trajectory, in order.

        ``atif.to_atif`` maps what this returns with ``include_details=True`` to an ATIF
        document.

        Raises ``grpc.RpcError`` with code ABORTED when turns were replaced or dropped
        while reading. Read again in that case.
        """
        req = pb.GetTrajectoryRequest(
            run_id=run_id, trajectory_id=trajectory_id, from_turn=from_turn, summary_only=summary_only,
            include_details=include_details,
        )
        summary = None
        turns: list[pb.Turn] = []
        for item in self._stub.GetTrajectory(req, timeout=self._read_timeout):
            if item.HasField("summary"):
                summary = item.summary
            else:
                turns.append(item.turn)
        return summary, turns

    def get_for_atif(self, run_id: str, trajectory_id: str) -> tuple[pb.TrajectorySummary, list[pb.Turn]]:
        """Reads one trajectory for ``atif.to_atif``: the summary with its details, and the turns it counts.

        A read may carry turns that were appended after the store read the summary. They are
        left out, so that the summary and the turns describe one state of the trajectory.
        """
        summary, turns = self.get(run_id, trajectory_id, include_details=True)
        return summary, turns[: summary.num_turns]

    def get_summaries(
        self,
        run_id: str,
        *,
        trajectory_ids: Sequence[str] = (),
        sample_keys: Sequence[str] = (),
        statuses: Iterable["pb.TrajectoryStatus"] = (),
        include_details: bool = False,
    ) -> pb.GetSummariesResponse:
        """Looks up specific trajectories by id or by sample key."""
        req = pb.GetSummariesRequest(
            run_id=run_id, trajectory_ids=trajectory_ids, sample_keys=sample_keys, statuses=list(statuses),
            include_details=include_details,
        )
        return self._stub.GetSummaries(req, timeout=self._timeout)

    def list(
        self,
        run_id: str,
        *,
        task_id: str = "",
        group_id: str = "",
        statuses: Iterable["pb.TrajectoryStatus"] = (),
        labels: Mapping[str, str] | None = None,
        page_size: int = 0,
    ) -> Iterable[pb.TrajectorySummary]:
        """Yields the summaries of a run's trajectories that match every given filter."""
        token = ""
        while True:
            req = pb.ListTrajectoriesRequest(
                run_id=run_id, task_id=task_id, group_id=group_id, statuses=list(statuses), labels=labels,
                page_size=page_size, page_token=token,
            )
            resp = self._stub.ListTrajectories(req, timeout=self._timeout)
            yield from resp.summaries
            token = resp.next_page_token
            if not token:
                return


class TrajectoryWriter:
    """The writer of one trajectory, as returned by ``TrajectoryStoreClient.open``."""

    def __init__(self, client: TrajectoryStoreClient, run_id: str, trajectory_id: str, write_token: str | None, summary):
        self._client = client
        self.run_id = run_id
        self.trajectory_id = trajectory_id
        #: An opaque string, or ``None`` when the trajectory was already finished at open.
        self.write_token = write_token
        #: The trajectory as it was when opened. ``summary.num_turns`` tells a restarted
        #: writer how much is already stored.
        self.summary = summary

    @property
    def finished(self) -> bool:
        """True when the trajectory was already finished at open. It can only be read."""
        return self.write_token is None

    def _require_open(self) -> None:
        if self.finished:
            raise FinishedError(f"trajectory {self.trajectory_id!r} is finished and can only be read")

    def append(self, turn: pb.Turn) -> int:
        """Saves one turn and returns the number of turns stored."""
        self._require_open()
        req = pb.AppendTurnRequest(
            run_id=self.run_id, trajectory_id=self.trajectory_id, write_token=self.write_token, turn=turn
        )
        try:
            return self._client._stub.AppendTurn(req, timeout=self._client._timeout).num_turns
        except grpc.RpcError as err:
            raise _translate(err) from err

    def truncate(self, num_turns_to_keep: int) -> int:
        """Drops every turn at or after ``num_turns_to_keep``."""
        self._require_open()
        req = pb.TruncateTrajectoryRequest(
            run_id=self.run_id, trajectory_id=self.trajectory_id, write_token=self.write_token,
            num_turns_to_keep=num_turns_to_keep,
        )
        try:
            return self._client._stub.TruncateTrajectory(req, timeout=self._client._timeout).num_turns
        except grpc.RpcError as err:
            raise _translate(err) from err

    def record_checkpoint(self, num_turns: int, reference: str) -> None:
        self._require_open()
        self._client.record_checkpoint(
            self.run_id, self.trajectory_id, num_turns, reference, write_token=self.write_token
        )

    def finish(
        self,
        status,
        *,
        total_reward: float | None = None,
        outcome: str = "",
        extra: Mapping[str, Any] | struct_pb2.Struct | None = None,
    ):
        """Finishes the trajectory. On a handle opened after the trajectory was finished,
        the store answers as for any repeated finish: ``already_finished`` for the same
        status, ``FinishedError`` for another."""
        return self._client.finish(
            self.run_id, self.trajectory_id, status, total_reward=total_reward, outcome=outcome, extra=extra,
            write_token=self.write_token,
        )
