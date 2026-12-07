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

package conformance

import (
	"fmt"
	"sort"
	"sync"

	"google.golang.org/grpc/codes"

	pb "github.com/gke-labs/rl-blocks/api/trajectorystore/v1alpha1"
)

// The requirements on the calls that read.

func checkGet(e *env) {
	e.mustRegister("a", &pb.RegisterTrajectoryRequest{SampleKey: "key"})
	token := e.writer("a")
	// More turns than a store is likely to read in one go.
	const n = 150
	for i := 0; i < n; i++ {
		e.mustAppend("a", token, turn(i, "v1"))
	}
	// e.get checks that the summary comes first and only turns follow.
	read := func(req *pb.GetTrajectoryRequest, wantFrom, wantTurns int) {
		req.RunId, req.TrajectoryId = e.run, "a"
		sum, turns, err := e.get(req)
		what := fmt.Sprintf("GetTrajectory with from_turn %d and summary_only %v", req.GetFromTurn(), req.GetSummaryOnly())
		e.ok(err, what)
		e.that(sum.GetTrajectoryId() == "a" && sum.GetSampleKey() == "key" && sum.GetNumTurns() == n, "%s returned the summary %v", what, sum)
		e.that(len(turns) == wantTurns, "%s returned %d turns, want %d", what, len(turns), wantTurns)
		for i, t := range turns {
			e.that(sameTurn(t, turn(wantFrom+i, "v1")), "%s returned at position %d the turn with index %d, want turn %d as written", what, i, t.GetIndex(), wantFrom+i)
		}
	}
	read(&pb.GetTrajectoryRequest{}, 0, n)
	read(&pb.GetTrajectoryRequest{FromTurn: 1}, 1, n-1)
	read(&pb.GetTrajectoryRequest{FromTurn: 97}, 97, n-97)
	read(&pb.GetTrajectoryRequest{FromTurn: n - 1}, n-1, 1)
	read(&pb.GetTrajectoryRequest{FromTurn: n}, n, 0)
	read(&pb.GetTrajectoryRequest{FromTurn: n + 100}, n, 0)
	read(&pb.GetTrajectoryRequest{SummaryOnly: true}, 0, 0)
	read(&pb.GetTrajectoryRequest{SummaryOnly: true, FromTurn: 3}, 0, 0)
	for _, summaryOnly := range []bool{false, true} {
		_, _, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "a", FromTurn: -1, SummaryOnly: summaryOnly})
		e.code(err, fmt.Sprintf("GetTrajectory with a negative from_turn and summary_only %v", summaryOnly), codes.InvalidArgument)
	}
	// A trajectory with no turns.
	e.mustRegister("empty", nil)
	_, turns, err := e.get(&pb.GetTrajectoryRequest{RunId: e.run, TrajectoryId: "empty"})
	e.ok(err, "GetTrajectory on a trajectory with no turns")
	e.that(len(turns) == 0, "GetTrajectory on a trajectory with no turns returned %d turns", len(turns))
}

func checkGetNotFound(e *env) {
	e.writer("a", "v1")
	for _, req := range []*pb.GetTrajectoryRequest{
		{RunId: e.run, TrajectoryId: "unknown"},
		{RunId: e.run, TrajectoryId: "unknown", SummaryOnly: true, IncludeExtra: true},
		{RunId: e.run, TrajectoryId: "unknown", FromTurn: 5},
		{RunId: e.run + "-other", TrajectoryId: "a"},
	} {
		_, _, err := e.get(req)
		e.code(err, fmt.Sprintf("GetTrajectory on the unknown trajectory %q of run %q", req.GetTrajectoryId(), req.GetRunId()), codes.NotFound)
	}
}

// lookupFixture creates the trajectories that the GetSummaries checks look up:
//
//	id   sample key  status
//	t4   k4          PENDING
//	t3   k3          COMPLETED
//	t2   shared      RUNNING
//	t1   shared      COMPLETED
//	t0   (none)      INFRA_FAILED
func lookupFixture(e *env) {
	for _, tr := range []struct{ id, key string }{{"t4", "k4"}, {"t3", "k3"}, {"t2", "shared"}, {"t1", "shared"}, {"t0", ""}} {
		e.mustRegister(tr.id, &pb.RegisterTrajectoryRequest{SampleKey: tr.key})
	}
	e.writer("t2")
	e.mustFinish("t3", completed)
	e.mustFinish("t1", completed)
	e.mustFinish("t0", infraFailed)
	// The same ids and keys in another run must never show up.
	_, err := e.c.RegisterTrajectory(e.ctx, &pb.RegisterTrajectoryRequest{RunId: e.run + "-other", TrajectoryId: "t9", SampleKey: "k9"})
	e.ok(err, "RegisterTrajectory")
	_, err = e.c.RegisterTrajectory(e.ctx, &pb.RegisterTrajectoryRequest{RunId: e.run + "-other", TrajectoryId: "t8", SampleKey: "shared"})
	e.ok(err, "RegisterTrajectory")
}

// lookup calls GetSummaries and returns the ids found, in the order of the
// response, and the two missing lists as printed by fmt.
//
// It fails the check unless the response is in the order of TS-100. The
// suite does not know the store's clock, so it takes the create_time values
// from the response itself: they must not decrease, and where two are equal
// the ids must be in the order of their bytes, which is how Go compares
// strings.
func (e *env) lookup(ids, keys []string, statuses ...pb.TrajectoryStatus) (found []string, missingIDs, missingKeys string) {
	resp, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: ids, SampleKeys: keys, Statuses: statuses})
	e.ok(err, "GetSummaries")
	found = []string{}
	for i, sum := range resp.GetSummaries() {
		found = append(found, sum.GetTrajectoryId())
		e.that(sum.GetCreateTime().IsValid(), "GetSummaries returned %q without a create_time", sum.GetTrajectoryId())
		if i > 0 {
			prev := resp.GetSummaries()[i-1]
			a, b := prev.GetCreateTime().AsTime(), sum.GetCreateTime().AsTime()
			e.that(a.Before(b) || (a.Equal(b) && prev.GetTrajectoryId() < sum.GetTrajectoryId()),
				"GetSummaries returned %q (create_time %v) before %q (create_time %v), which is not the order of create_time and then of the bytes of the id",
				prev.GetTrajectoryId(), a, sum.GetTrajectoryId(), b)
		}
	}
	return found, fmt.Sprint(resp.GetMissingTrajectoryIds()), fmt.Sprint(resp.GetMissingSampleKeys())
}

// sorted prints a copy of ids in sorted order, to compare them as a set.
func sorted(ids []string) string {
	ids = append([]string{}, ids...)
	sort.Strings(ids)
	return fmt.Sprint(ids)
}

func checkSummaries(e *env) {
	lookupFixture(e)
	for _, tc := range []struct {
		what     string
		ids      []string
		keys     []string
		statuses []pb.TrajectoryStatus
		want     string
	}{
		{"every id", []string{"t0", "t1", "t2", "t3", "t4"}, nil, nil, "[t0 t1 t2 t3 t4]"},
		{"a sample key that two trajectories share", nil, []string{"shared"}, nil, "[t1 t2]"},
		{"ids and keys that match the same trajectories, with repeats", []string{"t1", "t3", "t1"}, []string{"k3", "shared", "k3"}, nil, "[t1 t2 t3]"},
		{"an empty sample key, which must not match a trajectory without one", []string{"t4"}, []string{""}, nil, "[t4]"},
		{"nothing", nil, nil, nil, "[]"},
		{"an id and a key that exist only in another run", []string{"t9", "t3"}, []string{"k9"}, nil, "[t3]"},
		{"a status filter", []string{"t0", "t1", "t2", "t3", "t4"}, nil, []pb.TrajectoryStatus{completed}, "[t1 t3]"},
		{"a status filter with two statuses, by key and id", []string{"t0"}, []string{"shared", "k4"}, []pb.TrajectoryStatus{running, infraFailed, running}, "[t0 t2]"},
		{"a status filter that excludes every match", []string{"t4"}, []string{"k3"}, []pb.TrajectoryStatus{cancelled}, "[]"},
	} {
		found, _, _ := e.lookup(tc.ids, tc.keys, tc.statuses...)
		e.that(sorted(found) == tc.want, "GetSummaries with %s returned %v, want the trajectories %s", tc.what, found, tc.want)
	}
	// Many trajectories created at once, so that some may share a
	// create_time. Their ids differ in case, which the order of bytes and
	// the order of a dictionary treat differently. lookup checks the order.
	var (
		wg  sync.WaitGroup
		ids []string
	)
	for i := 0; i < 15; i++ {
		for _, prefix := range []string{"B", "a", "A", "b"} {
			id := fmt.Sprintf("%s-%02d", prefix, i)
			ids = append(ids, id)
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = e.register(id, nil)
			}()
		}
	}
	wg.Wait()
	first, _, _ := e.lookup(ids, nil)
	e.that(len(first) == len(ids), "GetSummaries returned %d of %d trajectories", len(first), len(ids))
	// The order belongs to the trajectories, not to the request.
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	second, _, _ := e.lookup(ids, nil)
	e.that(fmt.Sprint(first) == fmt.Sprint(second), "GetSummaries returned the same trajectories in two orders: %v and %v", first, second)
}

func checkSummariesMissing(e *env) {
	lookupFixture(e)
	for _, tc := range []struct {
		what        string
		ids         []string
		keys        []string
		statuses    []pb.TrajectoryStatus
		missingIDs  string
		missingKeys string
	}{
		{"everything found", []string{"t0", "t4"}, []string{"shared", "k3"}, nil, "[]", "[]"},
		{"unknown ids and keys, in an order that is not sorted", []string{"zz", "t0", "aa", "mm"}, []string{"k-z", "k3", "k-a"}, nil, "[zz aa mm]", "[k-z k-a]"},
		{"repeats and empty strings", []string{"zz", "", "t0", "zz", "", "aa", "zz"}, []string{"", "k-z", "k-z", ""}, nil, "[zz aa]", "[k-z]"},
		{"an id and a key that exist only in another run", []string{"t9"}, []string{"k9"}, nil, "[t9]", "[k9]"},
		{"a status filter that excludes matches", []string{"t0", "t1", "t2"}, []string{"k3", "k4", "shared"}, []pb.TrajectoryStatus{completed}, "[t0 t2]", "[k4]"},
		{"an id whose trajectory is returned because of its key, and the reverse", []string{"t3"}, []string{"k3"}, nil, "[]", "[]"},
		{"nothing", nil, nil, nil, "[]", "[]"},
	} {
		_, missingIDs, missingKeys := e.lookup(tc.ids, tc.keys, tc.statuses...)
		e.that(missingIDs == tc.missingIDs && missingKeys == tc.missingKeys, "GetSummaries with %s lists the missing ids %s and keys %s, want %s and %s",
			tc.what, missingIDs, missingKeys, tc.missingIDs, tc.missingKeys)
	}
}

// badStatusFilters are status filters that TS-102 rejects.
var badStatusFilters = map[string][]pb.TrajectoryStatus{
	"UNSPECIFIED":                 {0},
	"UNSPECIFIED among others":    {completed, 0, running},
	"an unknown value":            {99},
	"an unknown value among more": {pending, 7},
	"a negative value":            {-1},
}

func checkStatusFilter(e *env) {
	e.mustRegister("a", nil)
	for what, filter := range badStatusFilters {
		_, err := e.summaries(&pb.GetSummariesRequest{TrajectoryIds: []string{"a"}, Statuses: filter})
		e.code(err, "GetSummaries with a status filter that holds "+what, codes.InvalidArgument)
		_, err = e.summaries(&pb.GetSummariesRequest{Statuses: filter})
		e.code(err, "GetSummaries with no lookups and a status filter that holds "+what, codes.InvalidArgument)
	}
	// Every real status is accepted.
	found, _, _ := e.lookup([]string{"a"}, nil, pending, running, completed, truncated, infraFailed, cancelled)
	e.that(sorted(found) == "[a]", "GetSummaries with every status in the filter returned %v, want [a]", found)
}

// listed calls ListTrajectories until the last page and returns the sorted
// ids, as printed by fmt.
func (e *env) listed(req *pb.ListTrajectoriesRequest) string {
	ids := e.listAll(req)
	sort.Strings(ids)
	return fmt.Sprint(ids)
}

func checkListFilters(e *env) {
	// id, task, group, labels, final status.
	for _, tr := range []struct {
		id, task, group string
		labels          map[string]string
		status          pb.TrajectoryStatus
	}{
		{"t0", "task-a", "group-1", map[string]string{"step": "1", "split": "train"}, pending},
		{"t1", "task-a", "group-1", map[string]string{"step": "1", "split": "eval"}, running},
		{"t2", "task-a", "group-2", map[string]string{"step": "2", "split": "train"}, completed},
		{"t3", "task-b", "group-2", map[string]string{"step": "2"}, completed},
		{"t4", "task-b", "group-3", nil, infraFailed},
		{"t5", "", "", map[string]string{"split": ""}, cancelled},
	} {
		e.mustRegister(tr.id, &pb.RegisterTrajectoryRequest{TaskId: tr.task, GroupId: tr.group, Labels: tr.labels})
		switch tr.status {
		case pending:
		case running:
			e.writer(tr.id)
		default:
			e.mustFinish(tr.id, tr.status)
		}
	}
	_, err := e.c.RegisterTrajectory(e.ctx, &pb.RegisterTrajectoryRequest{RunId: e.run + "-other", TrajectoryId: "t9", TaskId: "task-a", Labels: map[string]string{"step": "1"}})
	e.ok(err, "RegisterTrajectory")

	for _, tc := range []struct {
		what string
		req  *pb.ListTrajectoriesRequest
		want string
	}{
		{"no filter", &pb.ListTrajectoriesRequest{}, "[t0 t1 t2 t3 t4 t5]"},
		{"a task id", &pb.ListTrajectoriesRequest{TaskId: "task-a"}, "[t0 t1 t2]"},
		{"a group id", &pb.ListTrajectoriesRequest{GroupId: "group-2"}, "[t2 t3]"},
		{"a task id and a group id", &pb.ListTrajectoriesRequest{TaskId: "task-b", GroupId: "group-2"}, "[t3]"},
		{"one status", &pb.ListTrajectoriesRequest{Statuses: []pb.TrajectoryStatus{completed}}, "[t2 t3]"},
		{"several statuses", &pb.ListTrajectoriesRequest{Statuses: []pb.TrajectoryStatus{pending, cancelled, running}}, "[t0 t1 t5]"},
		{"a status that no trajectory has", &pb.ListTrajectoriesRequest{Statuses: []pb.TrajectoryStatus{truncated}}, "[]"},
		{"one label", &pb.ListTrajectoriesRequest{Labels: map[string]string{"step": "2"}}, "[t2 t3]"},
		{"two labels", &pb.ListTrajectoriesRequest{Labels: map[string]string{"step": "1", "split": "train"}}, "[t0]"},
		{"a label with another value", &pb.ListTrajectoriesRequest{Labels: map[string]string{"step": "3"}}, "[]"},
		{"a label with an empty value", &pb.ListTrajectoriesRequest{Labels: map[string]string{"split": ""}}, "[t5]"},
		{"a label key that no trajectory has", &pb.ListTrajectoriesRequest{Labels: map[string]string{"other": ""}}, "[]"},
		{"a task id, a status and a label", &pb.ListTrajectoriesRequest{TaskId: "task-a", Statuses: []pb.TrajectoryStatus{completed, pending}, Labels: map[string]string{"split": "train"}}, "[t0 t2]"},
		{"a task id that no trajectory has", &pb.ListTrajectoriesRequest{TaskId: "task-c"}, "[]"},
	} {
		got := e.listed(tc.req)
		e.that(got == tc.want, "ListTrajectories with %s returned %s, want %s", tc.what, got, tc.want)
	}
	for what, filter := range badStatusFilters {
		_, err := e.list(&pb.ListTrajectoriesRequest{Statuses: filter})
		e.code(err, "ListTrajectories with a status filter that holds "+what, codes.InvalidArgument)
	}
}

// registerMany creates n PENDING trajectories with a label, several at a time.
func (e *env) registerMany(n int) {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	next := make(chan int)
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				_, err := e.register(fmt.Sprintf("t%05d", i), &pb.RegisterTrajectoryRequest{Labels: map[string]string{"parity": fmt.Sprint(i % 2)}})
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
				}
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	e.that(len(errs) == 0, "%d of %d RegisterTrajectory calls failed, the first: %v", len(errs), n, errs)
}

// pages follows the page tokens of a listing with a fixed page size. It
// fails the check when a page is larger than limit or a trajectory comes
// twice, and returns the number of trajectories and of pages.
func (e *env) pages(req *pb.ListTrajectoriesRequest, limit int) (total, pages int) {
	seen := map[string]bool{}
	for {
		resp, err := e.list(req)
		e.ok(err, fmt.Sprintf("ListTrajectories with page_size %d", req.GetPageSize()))
		pages++
		e.that(len(resp.GetSummaries()) <= limit, "ListTrajectories with page_size %d returned a page of %d, want at most %d", req.GetPageSize(), len(resp.GetSummaries()), limit)
		for _, sum := range resp.GetSummaries() {
			e.that(!seen[sum.GetTrajectoryId()], "ListTrajectories returned %q twice", sum.GetTrajectoryId())
			seen[sum.GetTrajectoryId()] = true
		}
		e.that(pages < 100000, "ListTrajectories did not reach a last page")
		if req.PageToken = resp.GetNextPageToken(); req.PageToken == "" {
			return len(seen), pages
		}
	}
}

func checkListPageSize(e *env) {
	// More than the largest page, so that every cap can be seen.
	const n = 1005
	e.registerMany(n)
	for _, tc := range []struct{ pageSize, limit int }{{0, 100}, {1, 1}, {7, 7}, {100, 100}, {999, 999}, {1000, 1000}, {1001, 1000}, {1 << 30, 1000}} {
		total, _ := e.pages(&pb.ListTrajectoriesRequest{PageSize: int32(tc.pageSize)}, tc.limit)
		e.that(total == n, "ListTrajectories with page_size %d returned %d trajectories over all pages, want %d", tc.pageSize, total, n)
	}
	for _, pageSize := range []int32{-1, -1000} {
		_, err := e.list(&pb.ListTrajectoriesRequest{PageSize: pageSize})
		e.code(err, fmt.Sprintf("ListTrajectories with page_size %d", pageSize), codes.InvalidArgument)
	}
}

func checkListPaging(e *env) {
	const n = 57
	e.registerMany(n)
	e.mustFinish("t00003", completed)
	for _, tc := range []struct {
		what string
		req  *pb.ListTrajectoriesRequest
		want int
	}{
		{"no filter", &pb.ListTrajectoriesRequest{PageSize: 5}, n},
		{"a label filter", &pb.ListTrajectoriesRequest{PageSize: 4, Labels: map[string]string{"parity": "1"}}, n / 2},
		{"a label and a status filter", &pb.ListTrajectoriesRequest{PageSize: 3, Labels: map[string]string{"parity": "0"}, Statuses: []pb.TrajectoryStatus{pending}}, n/2 + 1},
		{"a page size that divides the number of matches", &pb.ListTrajectoriesRequest{PageSize: 19}, n},
		{"one page", &pb.ListTrajectoriesRequest{PageSize: 100}, n},
	} {
		total, pages := e.pages(tc.req, int(tc.req.GetPageSize()))
		e.that(total == tc.want, "following the page tokens of ListTrajectories with %s returned %d trajectories, want %d", tc.what, total, tc.want)
		e.that(pages >= (tc.want+int(tc.req.GetPageSize())-1)/int(tc.req.GetPageSize()), "ListTrajectories with %s ended after %d pages", tc.what, pages)
	}
	// A listing that fits one page has no next page token.
	resp, err := e.list(&pb.ListTrajectoriesRequest{PageSize: 1000})
	e.ok(err, "ListTrajectories")
	e.that(len(resp.GetSummaries()) == n && resp.GetNextPageToken() == "", "ListTrajectories with every match on one page returned %d summaries and the next page token %q", len(resp.GetSummaries()), resp.GetNextPageToken())
	resp, err = e.list(&pb.ListTrajectoriesRequest{Labels: map[string]string{"parity": "none"}})
	e.ok(err, "ListTrajectories")
	e.that(len(resp.GetSummaries()) == 0 && resp.GetNextPageToken() == "", "ListTrajectories with no match returned %d summaries and the next page token %q", len(resp.GetSummaries()), resp.GetNextPageToken())
	// A string that is not a page token is refused.
	resp, err = e.list(&pb.ListTrajectoriesRequest{PageSize: 10})
	e.ok(err, "ListTrajectories")
	e.that(resp.GetNextPageToken() != "", "ListTrajectories with more matches than page_size returned no next page token")
	for what, token := range map[string]string{
		"a made-up string":                "this is not a page token",
		"a real token with text after it": resp.GetNextPageToken() + " and more",
	} {
		_, err := e.list(&pb.ListTrajectoriesRequest{PageSize: 10, PageToken: token})
		e.code(err, "ListTrajectories with "+what+" as page_token", codes.InvalidArgument)
	}
}
