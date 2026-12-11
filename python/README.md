# rl-blocks Python clients

Python clients for the rl-blocks blocks. Today this is the Trajectory Store client.

```python
from rl_blocks import trajectory_store as ts

store = ts.TrajectoryStoreClient("trajectory-store.rl-blocks.svc:9090")
writer = store.open(run_id="run-1", trajectory_id="episode-1", task_id="fix-test")
# One turn per model call: the new messages, then the reply.
writer.append(ts.Turn(
    index=0,
    steps=[
        ts.Step(source=ts.USER, message=ts.Content(text="Fix the failing test.")),
        ts.Step(
            source=ts.AGENT,
            message=ts.Content(text="Running the tests."),
            tool_calls=[ts.ToolCall(tool_call_id="c1", function_name="run_tests")],
            metrics=ts.Metrics(completion_token_ids=[11, 12, 13], logprobs=[-0.1, -0.2, -0.3]),
            llm_call_count=1,
            policy_version="7",
            prompt_suffix_token_ids=[1, 2, 3, 4],
        ),
    ],
))
# The next turn carries the result of the tool call of the turn before.
writer.append(ts.Turn(
    index=1,
    results=[ts.ObservationResult(source_call_id="c1", content=ts.Content(text="1 failed"))],
    steps=[
        ts.Step(source=ts.AGENT, message=ts.Content(text="Fixed."), llm_call_count=1, policy_version="7", prompt_prefix_len=7),
    ],
))
writer.finish(ts.COMPLETED, total_reward=1.0)

# The trajectory as an ATIF document.
summary, turns = store.get_for_atif("run-1", "episode-1")
document = ts.atif.to_atif(summary, turns)
```

The modules under `rl_blocks/trajectory_store/v1alpha1/` ending in `_pb2` are generated from
`proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto`. Do not edit them by hand.
See [docs/trajectory-store.md](../docs/trajectory-store.md) for the user guide and
[the specification](../blocks/trajectory-store/SPEC.md) for the rules of every call.
