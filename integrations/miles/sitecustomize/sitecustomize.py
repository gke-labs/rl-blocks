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

# Attaches the Trajectory Store turn writer to Miles' session server process when
# RL_BLOCKS_MILES_SESSION=1. Put this directory on PYTHONPATH. It does nothing in any other process.
import os as _os
import sys as _sys

if _os.environ.get("RL_BLOCKS_MILES_SESSION") == "1":
    try:
        from rl_blocks_miles import session_shim as _shim

        _shim.maybe_install()
    except Exception as _e:  # never break interpreter start
        print(f"[rl_blocks_miles] session shim not installed: {_e!r}", file=_sys.stderr, flush=True)
