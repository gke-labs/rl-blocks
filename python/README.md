# rl-blocks Python clients

Python clients for the rl-blocks blocks. Today this is the Trajectory Store client.

```python
from rl_blocks.trajectory_store import TrajectoryStoreClient, Turn, Message, TokenRecord

store = TrajectoryStoreClient("trajectory-store.rl-blocks.svc:9090")
writer = store.open(run_id="run-1", trajectory_id="episode-1")
writer.append(Turn(
    index=0,
    input_messages=[Message(role="user", content="Fix the failing test.")],
    output=Message(role="assistant", content="Looking at the test now."),
    tokens=TokenRecord(output_token_ids=[11, 12, 13], output_logprobs=[-0.1, -0.2, -0.3]),
    policy_version="7",
))
```

The modules under `rl_blocks/trajectory_store/v1alpha1/` ending in `_pb2` are generated from
`proto/rl_blocks/trajectory_store/v1alpha1/trajectory_store.proto`. Do not edit them by hand.
See [docs/trajectory-store.md](../docs/trajectory-store.md) for the user guide and
[the specification](../blocks/trajectory-store/SPEC.md) for the rules of every call.
