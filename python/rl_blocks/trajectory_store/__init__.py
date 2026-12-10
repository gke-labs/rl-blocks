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

"""Python client for the rl-blocks Trajectory Store."""

from rl_blocks.trajectory_store import atif
from rl_blocks.trajectory_store.client import (
    FinishedError,
    StaleWriterError,
    TrajectoryStoreClient,
    TrajectoryWriter,
    describe,
    to_struct,
)
from rl_blocks.trajectory_store.v1alpha1.trajectory_store_pb2 import (
    Agent,
    AudioSource,
    Checkpoint,
    Content,
    ContentPart,
    ImageSource,
    Metrics,
    ObservationResult,
    Step,
    StepSource,
    SubagentTrajectoryRef,
    ToolCall,
    TrajectoryDescription,
    TrajectoryStatus,
    TrajectorySummary,
    Turn,
)

COMPLETED = TrajectoryStatus.TRAJECTORY_STATUS_COMPLETED
TRUNCATED = TrajectoryStatus.TRAJECTORY_STATUS_TRUNCATED
INFRA_FAILED = TrajectoryStatus.TRAJECTORY_STATUS_INFRA_FAILED
CANCELLED = TrajectoryStatus.TRAJECTORY_STATUS_CANCELLED
PENDING = TrajectoryStatus.TRAJECTORY_STATUS_PENDING
RUNNING = TrajectoryStatus.TRAJECTORY_STATUS_RUNNING

SYSTEM = StepSource.STEP_SOURCE_SYSTEM
USER = StepSource.STEP_SOURCE_USER
AGENT = StepSource.STEP_SOURCE_AGENT

__all__ = [
    "AGENT",
    "Agent",
    "AudioSource",
    "CANCELLED",
    "COMPLETED",
    "Checkpoint",
    "Content",
    "ContentPart",
    "FinishedError",
    "INFRA_FAILED",
    "ImageSource",
    "Metrics",
    "ObservationResult",
    "PENDING",
    "RUNNING",
    "SYSTEM",
    "StaleWriterError",
    "Step",
    "StepSource",
    "SubagentTrajectoryRef",
    "TRUNCATED",
    "ToolCall",
    "TrajectoryDescription",
    "TrajectoryStatus",
    "TrajectoryStoreClient",
    "TrajectorySummary",
    "TrajectoryWriter",
    "Turn",
    "USER",
    "atif",
    "describe",
    "to_struct",
]
