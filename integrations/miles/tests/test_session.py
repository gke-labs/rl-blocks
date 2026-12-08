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

"""Turn mapping and the session server side, against a real store. Needs no Miles install."""

from __future__ import annotations

from types import SimpleNamespace

import pytest

from rl_blocks import trajectory_store as ts
from rl_blocks_miles import config, turns
from rl_blocks_miles.session import SessionPersistence


class Session(SimpleNamespace):
    """The fields of Miles' LinearTrajectory that the adapter reads, with Miles' commit and rollback steps."""

    def __init__(self, **fields):
        base = dict(
            messages=[], records=[], trajectory_token_ids=[], generated_checkpoint_message_ends=[],
            turn_args_history=[], num_assistant=0, evaluation=False, sampling_defaults={"temperature": 0.8},
            sampling_support_replay=False,
        )
        super().__init__(**{**base, **fields})

    def commit(self, request_messages, assistant, prompt_ids, completion, logprobs, version="3"):
        request = {"messages": request_messages, "temperature": 0.8, "input_ids": prompt_ids}
        out = [[lp, tok, None] for lp, tok in zip(logprobs, completion)]
        response = {
            "model": "m",
            "choices": [{"message": assistant, "meta_info": {"output_token_logprobs": out, "weight_version": version}}],
        }
        self.messages = self.messages + request_messages[len(self.messages):] + [assistant]
        self.trajectory_token_ids.append(prompt_ids + completion)
        self.turn_args_history.append(request)
        self.generated_checkpoint_message_ends.append(len(request_messages) + 1)
        self.num_assistant = len(self.generated_checkpoint_message_ends)
        self.records.append(SimpleNamespace(
            timestamp=2.0, request_timestamp=1.0, method="POST", path="/v1/chat/completions", status_code=200,
            request=request, response=response,
        ))

    def rollback_one(self):
        end = self.generated_checkpoint_message_ends[-2]
        self.messages = self.messages[:end]
        for name in ("trajectory_token_ids", "turn_args_history", "records", "generated_checkpoint_message_ends"):
            setattr(self, name, getattr(self, name)[:-1])
        self.num_assistant -= 1


def run_turns(session, on_commit, n=3, start=0):
    """Commits turns start..n-1 of a fixed episode."""
    for i in range(start, n):
        if i == 0:
            request, prompt = [{"role": "user", "content": "fix it"}], [1, 2, 3]
        else:
            # The agent sends back the history plus a tool result. Two prompt tokens are re-tokenized.
            request = session.messages + [{"role": "tool", "content": f"out {i}", "tool_call_id": f"c{i - 1}"}]
            prompt = session.trajectory_token_ids[-1][:-2] + [900 + i, 901 + i, 902 + i]
        call = {"id": f"c{i}", "type": "function", "function": {"name": "bash", "arguments": '{"cmd": "ls"}'}}
        assistant = {"role": "assistant", "content": f"step {i}", "tool_calls": [call]}
        session.commit(request, assistant, prompt, [50 + i, 60 + i], [-0.1234567890123 - i, -1e-9])
        on_commit(session)


def make(store, mode="sync"):
    return SessionPersistence(
        store, run_id=store.run, mode=mode, metrics=config.Metrics("", keep_events=True), record_factory=SimpleNamespace
    )


def rebuilt_equals(original, fields):
    assert fields["messages"] == original.messages
    assert fields["trajectory_token_ids"] == original.trajectory_token_ids
    assert fields["generated_checkpoint_message_ends"] == original.generated_checkpoint_message_ends
    assert fields["num_assistant"] == original.num_assistant
    assert fields["sampling_defaults"] == original.sampling_defaults
    for got, want in zip(fields["records"], original.records, strict=True):
        assert got.request == want.request and got.response == want.response  # float64 log-probs, exactly
        assert (got.timestamp, got.request_timestamp, got.status_code) == (2.0, 1.0, 200)
    assert fields["turn_args_history"] == original.turn_args_history


def test_lcp():
    assert turns.lcp([], [1]) == 0 and turns.lcp([1, 2, 3], [1, 2, 3, 4]) == 3
    for k in range(9):
        a = list(range(8))
        b = a[:k] + [99] + a[k + 1:]
        assert turns.lcp(a, b) == min(k, 8) and turns.lcp(b, a) == min(k, 8)
    assert turns.lcp([5], [6]) == 0


def test_turn_fields_and_exact_rebuild():
    session = Session()
    run_turns(session, lambda s: None)
    stored = [turns.turn_from_session(session, i) for i in range(3)]
    t = stored[1]
    assert t.index == 1 and t.policy_version == "3"
    assert [m.role for m in t.input_messages] == ["tool"] and t.output.tool_calls[0].name == "bash"
    assert t.tokens.input_prefix_len == 3 and list(t.tokens.input_token_ids) == [901, 902, 903]
    assert list(t.tokens.output_token_ids) == [51, 61] and t.usage.latency_ms == 1000
    fields, info = turns.rebuild_fields(turns.session_labels(session), stored, record_factory=SimpleNamespace)
    rebuilt_equals(session, fields)
    assert info["versions"] == {"3"}


def test_names_fit_the_store_limits():
    session = Session()
    session.commit([{"role": "user", "content": "hi"}], {"role": "assistant", "content": "x"}, [1], [2], [-0.1])
    session.records[0].response["model"] = "m\x00" + "n" * 400
    turn = turns.turn_from_session(session, 0)
    assert "\x00" not in turn.model and len(turn.model.encode()) == 256
    assert len(turns.session_labels(session)[turns.LABEL_SESSION].encode()) <= 256


def test_restart_rebuilds_session_and_fences_the_old_writer(store):
    old = make(store)
    session = Session()
    old.on_create("s1", session)
    assert isinstance(session._rlb.writer.write_token, str) and session._rlb.writer.write_token
    run_turns(session, lambda s: old.on_commit("s1", s), n=2)
    assert store.summary("s1").num_turns == 2

    new = make(store)  # the relaunched session server
    rebuilt = new.rehydrate("s1", lambda **f: Session(**f))
    assert rebuilt is not None and rebuilt.num_assistant == 2
    assert rebuilt.trajectory_token_ids == session.trajectory_token_ids and rebuilt.messages == session.messages
    run_turns(rebuilt, lambda s: new.on_commit("s1", s), n=3, start=2)
    assert store.summary("s1").num_turns == 3 and store.summary("s1").takeovers == 1

    # The old process is still alive and commits a turn: rejected, and it stops writing.
    run_turns(session, lambda s: old.on_commit("s1", s), n=3, start=2)
    assert session._rlb.fenced and store.summary("s1").num_turns == 3
    assert any(e["event"] == "fenced" for e in old.metrics.events)
    # It does not take the session back either.
    assert old.rehydrate("s1", Session) is None and store.summary("s1").takeovers == 1


def test_unknown_deleted_and_finished_sessions_are_not_rebuilt(store):
    p = make(store)
    assert p.rehydrate("never-created", Session) is None and not store.exists("never-created")
    a, b = Session(), Session()
    p.on_create("a", a)
    p.on_create("b", b)
    p.on_delete("a", a)
    store.finish(store.run, "b", ts.COMPLETED)
    assert p.rehydrate("a", Session) is None and p.rehydrate("b", Session) is None


def test_store_outage_does_not_block_and_heals(store):
    p = make(store)
    p._cooldown_s = 0.0
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=1)
    store.down = True
    run_turns(session, lambda s: p.on_commit("s", s), n=3, start=1)  # no exception reaches the serving path
    store.down = False
    assert store.summary("s").num_turns == 1 and len(session._rlb.pending) == 2
    run_turns(session, lambda s: p.on_commit("s", s), n=4, start=3)
    assert store.summary("s").num_turns == 4 and not session._rlb.pending


def test_one_step_rollback_replaces_the_turn(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=2)
    session.rollback_one()
    request = session.messages + [{"role": "tool", "content": "different", "tool_call_id": "c0"}]
    session.commit(request, {"role": "assistant", "content": "retry"}, [1, 2, 3, 50, 7], [8], [-0.5])
    p.on_commit("s", session)
    stored = store.turns("s")
    assert len(stored) == 2 and stored[1].output.content == "retry"
    fields, _ = turns.rebuild_fields(turns.session_labels(session), stored, record_factory=SimpleNamespace)
    rebuilt_equals(session, fields)


def test_store_record_that_diverged_is_rewritten_from_the_session(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=2)
    session._rlb.writer.truncate(1)  # the store holds fewer turns than the session
    run_turns(session, lambda s: p.on_commit("s", s), n=3, start=2)  # index 2 is refused: OUT_OF_RANGE
    assert any(e["event"] == "out_of_range" for e in p.metrics.events)
    stored = store.turns("s")
    assert [t.index for t in stored] == [0, 1, 2]
    fields, _ = turns.rebuild_fields(turns.session_labels(session), stored, record_factory=SimpleNamespace)
    rebuilt_equals(session, fields)


def test_session_stops_writing_when_its_owner_finished_the_trajectory(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=1)
    store.finish(store.run, "s", ts.CANCELLED)  # by the episode owner
    run_turns(session, lambda s: p.on_commit("s", s), n=2, start=1)
    assert session._rlb.fenced and store.summary("s").num_turns == 1


def test_turn_the_store_refuses_for_good_stops_the_writes_only(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=1)
    # A turn above the store's size limit: RESOURCE_EXHAUSTED.
    big = "x" * (40 << 20)
    session.commit(session.messages + [{"role": "tool", "content": big}], {"role": "assistant", "content": "y"},
                   [1, 2, 3, 50, 60, 9], [5], [-0.2])
    p.on_commit("s", session)
    assert session._rlb.broken and not session._rlb.fenced
    assert any(e["event"] == "turn_rejected" for e in p.metrics.events)
    run_turns(session, lambda s: p.on_commit("s", s), n=3, start=2)  # later commits are not sent
    assert store.summary("s").num_turns == 1


def test_flush_sends_the_last_turn_and_drops_a_rolled_back_one(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=2)
    store.down = True
    run_turns(session, lambda s: p.on_commit("s", s), n=3, start=2)  # the episode's last turn, not stored
    store.down = False
    p.flush("s", session, 3)  # no later commit would send it, and the pause after the failure is ignored
    assert store.summary("s").num_turns == 3

    # Miles rolls the last turn back and the agent never commits a replacement.
    session.rollback_one()
    p.flush("s", session, 2)
    assert [t.index for t in store.turns("s")] == [0, 1]


def test_async_mode_writes_in_order(store):
    p = make(store, mode="async")
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=3)
    p.flush("s", session, 3, timeout=5)
    assert [t.index for t in store.turns("s")] == [0, 1, 2]


def test_rebuilt_session_spanning_policy_versions_is_not_trained(store):
    old = make(store)
    session = Session()
    old.on_create("s", session)
    run_turns(session, lambda s: old.on_commit("s", s), n=1)
    new = make(store)
    rebuilt = new.rehydrate("s", Session)
    assert new.drop_reason("s", rebuilt) is None
    rebuilt.commit(rebuilt.messages + [{"role": "tool", "content": "x"}], {"role": "assistant", "content": "y"},
                   [1, 2, 3, 50, 60, 9], [5], [-0.2], version="4")
    new.on_commit("s", rebuilt)
    assert new.drop_reason("s", rebuilt) == "mixed_policy"
    assert store.summary("s").mixed_policy_versions


def test_flush_rewrites_a_record_the_store_refused(store):
    p = make(store)
    session = Session()
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=3)
    session._rlb.writer.truncate(1)  # the store holds fewer turns than the session
    session._rlb.resync = True  # as after an OUT_OF_RANGE answer with no later commit
    p.flush("s", session, 3)
    assert [t.index for t in store.turns("s")] == [0, 1, 2]


def test_session_the_store_refuses_to_open_does_not_pause_the_others(store):
    p = make(store)
    odd = Session(sampling_defaults={"stop": ["x" * 400] * 50})  # label value far above any limit
    ok = Session()
    p.on_create("odd", odd)
    assert getattr(odd, "_rlb", None) is None and odd._rlb_refused
    p.on_create("ok", ok)
    run_turns(ok, lambda s: p.on_commit("ok", s), n=2)
    run_turns(odd, lambda s: p.on_commit("odd", s), n=2)  # not saved, not retried, no exception
    assert store.summary("ok").num_turns == 2 and not store.exists("odd")


def test_rebuild_that_fails_does_not_take_the_session_over(store):
    old = make(store)
    session = Session()
    old.on_create("s", session)
    run_turns(session, lambda s: old.on_commit("s", s), n=1)
    new = make(store)
    new._record_factory = lambda **f: (_ for _ in ()).throw(ValueError("cannot build"))
    assert new.rehydrate("s", Session) is None
    assert store.summary("s").takeovers == 0
    run_turns(session, lambda s: old.on_commit("s", s), n=2, start=1)  # the old writer still owns it
    assert store.summary("s").num_turns == 2


def test_long_session_settings_use_several_labels(store):
    p = make(store)
    session = Session(sampling_defaults={"temperature": 0.8, "stop": ["</done>"] * 60})
    labels = turns.session_labels(session)
    assert len(labels) > 1 and all(len(v.encode()) <= 256 for v in labels.values())
    p.on_create("s", session)
    run_turns(session, lambda s: p.on_commit("s", s), n=1)
    rebuilt = make(store).rehydrate("s", Session)
    assert rebuilt.sampling_defaults == session.sampling_defaults


def test_too_many_queued_turns_stop_the_saving(store, monkeypatch):
    from rl_blocks_miles import session as session_module

    monkeypatch.setattr(session_module, "_MAX_QUEUED_TURNS", 2)
    p = make(store)
    p._cooldown_s = 0.0
    session = Session()
    p.on_create("s", session)
    store.down = True
    run_turns(session, lambda s: p.on_commit("s", s), n=4)
    store.down = False
    assert session._rlb.broken and not session._rlb.pending


class _Registry:
    """Stand-ins for the Miles classes that the shim wraps, with the same method names."""

    def __init__(self):
        self.sessions = {}

    def create_session(self, **_):
        sid = f"sid-{len(self.sessions)}"
        self.sessions[sid] = self.session_class()
        return sid

    def get_session(self, session_id):
        if session_id not in self.sessions:
            raise KeyError(session_id)
        return self.sessions[session_id]


class _Core:
    def __init__(self, registry):
        self.registry = registry

    async def delete_session(self, session_id, *, samples_received=True):
        self.registry.sessions.pop(session_id)

    async def collect_samples(self, session_id, *, max_seq_len):
        return "samples"


@pytest.fixture
def shim(monkeypatch):
    """The shim installed on stand-in classes. Returns a function that installs it with a given factory."""
    import sys
    import types

    from rl_blocks_miles import session_shim

    class LinearTrajectory(Session):
        def append_record(self, record):
            pass

    lt = types.ModuleType("miles.rollout.session.linear_trajectory")
    lt.SessionRegistry = type("SessionRegistry", (_Registry,), {"session_class": LinearTrajectory})
    lt.LinearTrajectory = LinearTrajectory
    core = types.ModuleType("miles.rollout.session.core")
    core.SessionCore = type("SessionCore", (_Core,), {})
    session_pkg = types.ModuleType("miles.rollout.session")
    session_pkg.core, session_pkg.linear_trajectory = core, lt
    for name, module in {"miles": types.ModuleType("miles"), "miles.rollout": types.ModuleType("miles.rollout"),
                         "miles.rollout.session": session_pkg, "miles.rollout.session.core": core,
                         "miles.rollout.session.linear_trajectory": lt}.items():
        monkeypatch.setitem(sys.modules, name, module)

    def install(make_persistence):
        monkeypatch.setattr(session_shim, "_installed", False)
        session_shim.install(make=make_persistence)
        return lt, core

    return install


def test_shim_saves_through_the_wrapped_methods_and_rebuilds(store, shim):
    import asyncio

    lt, core = shim(lambda: make(store))
    registry = lt.SessionRegistry()
    sid = registry.create_session()
    session = registry.get_session(sid)
    run_turns(session, lambda s: s.append_record(None), n=2)
    assert store.summary(sid).num_turns == 2

    restarted = lt.SessionRegistry()  # a new server process: it does not know the session
    rebuilt = restarted.get_session(sid)
    assert rebuilt.trajectory_token_ids == session.trajectory_token_ids and store.summary(sid).takeovers == 1
    with pytest.raises(KeyError):
        restarted.get_session("unknown")

    # The old server lost the session: its next write is refused and it stops serving it.
    run_turns(session, lambda s: s.append_record(None), n=3, start=2)
    with pytest.raises(KeyError):
        registry.get_session(sid)

    # Collecting flushes first, and deleting marks the trajectory so that it is not rebuilt again.
    run_turns(rebuilt, lambda s: s.append_record(None), n=3, start=2)
    rebuilt.rollback_one()
    assert asyncio.run(core.SessionCore(restarted).collect_samples(sid, max_seq_len=None)) == "samples"
    assert store.summary(sid).num_turns == 2
    asyncio.run(core.SessionCore(restarted).delete_session(sid))
    assert store.summary(sid).labels[turns.LABEL_CLOSED] == "1"
    with pytest.raises(KeyError):
        lt.SessionRegistry().get_session(sid)


def test_shim_with_a_broken_setting_leaves_the_server_as_stock(shim):
    import asyncio

    def broken():
        raise KeyError("RL_BLOCKS_RUN_ID")

    lt, core = shim(broken)
    registry = lt.SessionRegistry()
    sid = registry.create_session()
    registry.get_session(sid).append_record(None)
    assert asyncio.run(core.SessionCore(registry).collect_samples(sid, max_seq_len=None)) == "samples"
    asyncio.run(core.SessionCore(registry).delete_session(sid))


def test_only_the_session_server_process_is_touched():
    from rl_blocks_miles import session_shim

    assert session_shim.is_session_server_process(["python3", "-m", "miles.rollout.session.server", "--config-json", "{}"])
    assert not session_shim.is_session_server_process(["python3", "/root/miles/train.py"])
    assert not session_shim.is_session_server_process(["python3", "-m", "pytest"])
