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

package server

// Names that the tests in package server_test need. Those tests live outside
// the package so that they can use the backends, which import it.

// ToStatus is toStatus.
var ToStatus = toStatus

// SetMaxTurns changes the largest number of turns in one trajectory, and
// returns a function that puts the value back.
func SetMaxTurns(n int32) (restore func()) {
	old := maxTurns
	maxTurns = n
	return func() { maxTurns = old }
}

// SetTurnBatch changes how many turns and bytes GetTrajectory reads from the
// backend at a time, and returns a function that puts the values back.
func SetTurnBatch(turns int, bytes int64) (restore func()) {
	oldTurns, oldBytes := turnBatchSize, turnBatchBytes
	turnBatchSize, turnBatchBytes = turns, bytes
	return func() { turnBatchSize, turnBatchBytes = oldTurns, oldBytes }
}
