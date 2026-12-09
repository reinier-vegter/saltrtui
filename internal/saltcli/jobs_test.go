package saltcli

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const jobListFixture = `{"20260925123000000000":{"Function":"state.apply","Target":"web-*","Target-type":"glob","StartTime":"2026, Sep 25 12:30:00"},"20260925124000000000":{"Function":"grains.items","Target":["web-01"],"Target-type":"list","StartTime":"2026, Sep 25 12:40:00"}}`
const jobList3008Fixture = `[{"Function":"runner.state.orchestrate","Arguments":[],"Target":"master","Target-type":"list","User":"root","JID":"20260925123000000000","StartTime":"2026, Sep 25 12:30:00"},{"Function":"state.highstate","Arguments":[],"Target":["web-01"],"Target-type":"list","User":"root","JID":"20260925124000000000","StartTime":"2026, Sep 25 12:40:00"}]`
const jobDetailFixture = `{"jid":"20260925124000000000","Function":"grains.items","Target":["web-01"],"Target-type":"list","StartTime":"2026, Sep 25 12:40:00","Minions":["web-01","web-02"],"Result":{"web-01":{"return":{"nested":[1,false]},"retcode":0,"success":true}}}`

func TestJobsCommandsAndCachedReturn(t *testing.T) {
	g := New("/etc/salt")
	var calls [][]string
	g.run = func(_ context.Context, binary string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{binary}, args...))
		if len(args) > 2 && args[2] == "jobs.list_job" {
			return []byte(jobDetailFixture), nil
		}
		return []byte(jobListFixture), nil
	}
	items, err := g.ListRecentJobs(context.Background())
	if err != nil || len(items) != 2 || items[0].JID != "20260925124000000000" || items[0].Target != "web-01" {
		t.Fatalf("recent jobs: %+v %v", items, err)
	}
	detail, err := g.ReadJob(context.Background(), items[0].JID)
	if err != nil || len(detail.Minions) != 2 || len(detail.Returns) != 1 || detail.Returns["web-01"].Retcode == nil || *detail.Returns["web-01"].Retcode != 0 {
		t.Fatalf("job detail: %+v %v", detail, err)
	}
	var value map[string]any
	if err := json.Unmarshal(detail.Returns["web-01"].Value, &value); err != nil || value["nested"] == nil {
		t.Fatalf("nested return lost: %s %v", detail.Returns["web-01"].Value, err)
	}
	want := [][]string{{"salt-run", "-c", "/etc/salt", "jobs.list_jobs_filter", "500", "--out=json", "--no-color"}, {"salt-run", "-c", "/etc/salt", "jobs.list_job", "20260925124000000000", "--out=json", "--no-color"}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("got argv %v; want %v", calls, want)
	}
}

func TestSalt3008ArrayJobs(t *testing.T) {
	g := New("")
	g.run = func(context.Context, string, ...string) ([]byte, error) { return []byte(jobList3008Fixture), nil }
	items, err := g.ListRecentJobs(context.Background())
	if err != nil || len(items) != 2 || items[0].Function != "state.highstate" || items[1].Function != "runner.state.orchestrate" {
		t.Fatalf("Salt 3008 array cache: %+v %v", items, err)
	}
}

func TestJobsToleratesDuplicateMismatchedAndMalformedCacheEntries(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"duplicate JIDs", `[{"JID":"20260925124000000000","Function":"state.highstate","Target":"*","StartTime":"now"},{"JID":"20260925124000000000","Function":"state.highstate","Target":"*","StartTime":"now"}]`, 1},
		{"mismatched inner JID", `{"20260925124000000000":{"JID":"20260925125000000000","Function":"state.highstate","Target":"*","StartTime":"now"}}`, 1},
		{"narrow list shape", `[{"JID":"20260925124000000000","Function":"state.highstate","Target":"*","StartTime":"now","Minions":{"web-01":true},"Result":"not-used"}]`, 1},
	}
	for _, tc := range cases {
		g := New("")
		g.run = func(context.Context, string, ...string) ([]byte, error) { return []byte(tc.body), nil }
		items, err := g.ListRecentJobs(context.Background())
		if err != nil || len(items) != tc.want {
			t.Fatalf("%s: %+v %v; want %d item(s)", tc.name, items, err, tc.want)
		}
		if items[0].JID != "20260925124000000000" {
			t.Fatalf("%s: used non-authoritative identity %q", tc.name, items[0].JID)
		}
	}

	// One malformed record must not hide a healthy neighbour.
	g := New("")
	g.run = func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`[{"JID":"20260925124000000000","Function":"state.highstate","Target":"*","StartTime":"now"},{"JID":"20260925125000000000","Function":"","Target":"*","StartTime":"now"}]`), nil
	}
	items, err := g.ListRecentJobs(context.Background())
	if err != nil || len(items) != 1 || items[0].JID != "20260925124000000000" {
		t.Fatalf("partially valid list: %+v %v", items, err)
	}
}

func TestJobsRejectInvalidOrExpiredCacheData(t *testing.T) {
	for _, body := range []string{`null`, `[null]`, `[{"JID":"bad","Function":"state.highstate","Target":"*","StartTime":"now"}]`,
		`{"bad":{"Function":"test.ping","Target":"*","StartTime":"now"}}`, `{"20260925124000000000":{"Target":"*"}}`, `{} {}`} {
		g := New("")
		g.run = func(context.Context, string, ...string) ([]byte, error) { return []byte(body), nil }
		if _, err := g.ListRecentJobs(context.Background()); err == nil {
			t.Fatalf("accepted invalid list %s", body)
		}
	}
	g := New("")
	for _, empty := range []string{`{}`, `[]`} {
		g.run = func(context.Context, string, ...string) ([]byte, error) { return []byte(empty), nil }
		if items, err := g.ListRecentJobs(context.Background()); err != nil || items == nil || len(items) != 0 {
			t.Fatalf("empty cache %s: %v %v", empty, items, err)
		}
	}
	for _, body := range []string{`{}`, `{"jid":"20260925124000000000","Function":"test.ping","Target":"*","StartTime":"now"}`, `{"jid":"20260925124000000000","Function":"test.ping","Target":"*","StartTime":"now","Result":null}`, `{"jid":"20260925124000000000","Function":"test.ping","Target":"*","StartTime":"now","Result":{"web-01":true}}`} {
		g.run = func(context.Context, string, ...string) ([]byte, error) { return []byte(body), nil }
		if _, err := g.ReadJob(context.Background(), "20260925124000000000"); err == nil {
			t.Fatalf("accepted invalid detail %s", body)
		}
	}
	g.run = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("unsafe jid reached runner")
		return nil, nil
	}
	if _, err := g.ReadJob(context.Background(), "123;whoami"); err == nil {
		t.Fatal("unsafe jid accepted")
	}
	if _, err := g.ReadJob(context.Background(), strings.Repeat("1", 100)); err == nil {
		t.Fatal("unbounded jid accepted")
	}
}

func jobRecord(index int, function string) map[string]any {
	return map[string]any{
		"JID":         fmt.Sprintf("202609010000%08d", index),
		"Function":    function,
		"Target":      "web-*",
		"Target-type": "glob",
		"StartTime":   "2026, Sep 01 00:00:00",
	}
}

func TestJobListFiltersInspectionRunnersExactly(t *testing.T) {
	functions := []string{
		"runner.jobs.list_job", "runner.jobs.list_jobs_filter", "runner.jobs.list_jobs",
		"runner.jobs.lookup_jid", "runner.jobs.print_job", "runner.jobs.exit_success",
		"runner.jobs.last_run",
		"runner.jobs.list_job_custom", "runner.state.orchestrate", "state.highstate", "runner.jobs.list_jobs_filter ",
	}
	records := make([]map[string]any, len(functions))
	for i, function := range functions {
		records[i] = jobRecord(len(functions)-i, function)
	}
	body, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	g := New("")
	g.run = func(context.Context, string, ...string) ([]byte, error) {
		calls++
		return body, nil
	}
	items, err := g.ListRecentJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantFunctions := []string{"runner.jobs.list_job_custom", "runner.state.orchestrate", "state.highstate", "runner.jobs.list_jobs_filter "}
	if len(items) != len(wantFunctions) {
		t.Fatalf("visible items = %+v; want %d", items, len(wantFunctions))
	}
	for i, function := range wantFunctions {
		if items[i].Function != function {
			t.Fatalf("item %d function = %q; want %q", i, items[i].Function, function)
		}
	}
	if calls != 1 {
		t.Fatalf("list calls = %d; want 1", calls)
	}

	// An all-inspection response is a successful empty list, not malformed.
	onlyInspection, err := json.Marshal([]map[string]any{jobRecord(2, "runner.jobs.list_job"), jobRecord(1, "runner.jobs.lookup_jid")})
	if err != nil {
		t.Fatal(err)
	}
	g.run = func(context.Context, string, ...string) ([]byte, error) { return onlyInspection, nil }
	items, err = g.ListRecentJobs(context.Background())
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("all-filtered list = %v, %v; want successful empty", items, err)
	}
}

func TestJobListRawAndVisibleBounds(t *testing.T) {
	makeBody := func(count int, object bool) []byte {
		if object {
			records := make(map[string]any, count)
			for i := range count {
				record := jobRecord(count-i, "test.ping")
				records[record["JID"].(string)] = record
			}
			body, err := json.Marshal(records)
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
		records := make([]map[string]any, count)
		for i := range count {
			records[i] = jobRecord(count-i, "test.ping")
		}
		body, err := json.Marshal(records)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, object := range []bool{false, true} {
		for _, count := range []int{50, 500, 501} {
			body := makeBody(count, object)
			g := New("")
			calls := 0
			g.run = func(context.Context, string, ...string) ([]byte, error) {
				calls++
				return body, nil
			}
			items, err := g.ListRecentJobs(context.Background())
			switch {
			case count == 501:
				if err == nil || !strings.Contains(err.Error(), "bounded") {
					t.Fatalf("object=%t count=%d: err = %v; want bounded error", object, count, err)
				}
			case count == 500:
				if err != nil || len(items) != visibleJobLimit {
					t.Fatalf("object=%t count=%d: items=%d err=%v; want %d", object, count, len(items), err, visibleJobLimit)
				}
				if items[0].JID != fmt.Sprintf("202609010000%08d", 500) ||
					items[len(items)-1].JID != fmt.Sprintf("202609010000%08d", 451) {
					t.Fatalf("object=%t count=%d: retained window is not the newest %d", object, count, visibleJobLimit)
				}
			default:
				if err != nil || len(items) != count {
					t.Fatalf("object=%t count=%d: items=%d err=%v; want %d", object, count, len(items), err, count)
				}
			}
			if calls != 1 {
				t.Fatalf("object=%t count=%d: list calls = %d; want 1", object, count, calls)
			}
		}
	}
}
