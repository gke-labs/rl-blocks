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

"""The mapping between a session checkpoint and a stored turn, through a real store."""

from __future__ import annotations

from fakes import FakeRegistry, FakeSession, Record, commit_turn
from rl_blocks.trajectory_store import atif
from rl_blocks_miles import miles_seam, turns


def _store_session(store, trajectory_id: str, session: FakeSession) -> None:
    writer = store.open(store.run, trajectory_id)
    for i in range(len(session.records)):
        writer.append(turns.to_turn(miles_seam.turn_view(session, i)))


def test_a_stored_session_is_rebuilt_exactly(store):
    session = FakeSession(sampling_defaults={"temperature": 0.8, "top_k": 40}, priority=3)
    for _ in range(3):
        commit_turn(session)
    _store_session(store, "t", session)

    plan, versions = turns.replay_plan(store.turns("t"))
    registry = FakeRegistry()
    settings = miles_seam.session_settings(session)
    rebuilt = registry.get_session(miles_seam.rebuild_session(registry, settings, plan, Record))

    assert versions == {"7"}
    # Token ids, log-probs with their missing entries and shapes, requests with integer values, messages.
    assert rebuilt.state() == session.state()
    assert isinstance(rebuilt.records[0].request["top_k"], int)


def test_a_stored_session_is_an_atif_document(store):
    session = FakeSession()
    for _ in range(3):
        commit_turn(session)
    _store_session(store, "t", session)

    summary = store.summary("t")
    assert (summary.num_turns, summary.first_policy_version, summary.mixed_policy_versions) == (3, "7", False)
    document = atif.to_atif(*store.get_for_atif(store.run, "t"))
    steps = document["steps"]
    assert [s["source"] for s in steps] == ["system", "user", "agent", "agent", "agent"]
    assert [s["step_id"] for s in steps] == [1, 2, 3, 4, 5]
    first, second = steps[2], steps[3]
    assert first["message"] == "step 0" and first["reasoning_content"] == "hm"
    assert first["tool_calls"][0]["arguments"] == {"path": "a.py", "line": 3}
    # The tool result that the second call brought is on the step that made the call.
    assert first["observation"]["results"][0] == {"source_call_id": "call-0", "content": "out 1"}
    assert first["metrics"]["completion_token_ids"] == [50, 60, 70]
    assert first["metrics"]["prompt_token_ids"] == [1, 2, 3]
    assert second["metrics"]["prompt_token_ids"] == session.records[1].request["input_ids"]
    assert first["extra"][atif.EXTENSION_KEY]["policy_version"] == "7"


def test_messages_that_atif_cannot_link_are_still_stored(store):
    session = FakeSession()
    commit_turn(session, arguments="not json")
    commit_turn(session, arguments="[1, NaN]")
    # The agent answered a tool call that the reply before did not make.
    session.messages[3]["tool_call_id"] = "other"
    commit_turn(session, tool_call_id=None)
    _store_session(store, "t", session)

    stored = store.turns("t")
    assert stored[0].steps[-1].tool_calls[0].extra["arguments_text"] == "not json"
    assert stored[1].steps[-1].tool_calls[0].extra["arguments_text"] == "[1, NaN]"
    assert [r.source_call_id for r in stored[1].results] == [""]
    assert [r.source_call_id for r in stored[2].results] == ["call-1"]
    assert len(stored[2].steps[-1].tool_calls) == 0
    atif.to_atif(*store.get_for_atif(store.run, "t"))
    plan, _ = turns.replay_plan(stored)
    registry = FakeRegistry()
    rebuilt = registry.get_session(miles_seam.rebuild_session(registry, {}, plan, Record))
    assert rebuilt.messages == session.messages


def test_replay_stops_at_a_turn_the_adapter_did_not_write(store):
    session = FakeSession()
    commit_turn(session)
    _store_session(store, "t", session)
    from rl_blocks import trajectory_store as ts

    writer = store.open(store.run, "t")
    writer.append(ts.Turn(index=1, steps=[ts.Step(source=ts.USER, message=ts.Content(text="by another writer"))]))
    plan, _ = turns.replay_plan(store.turns("t"))
    assert len(plan) == 1


def test_longest_common_prefix():
    assert turns.lcp([1, 2, 3, 4], [1, 2, 9, 4]) == 2
    assert turns.lcp([1, 2], [1, 2, 3]) == 2
    assert turns.lcp([], [1]) == 0
    assert turns.lcp([5], [6]) == 0
