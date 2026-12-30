package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTimelineRefresh(t *testing.T) {
	root := t.TempDir()
	const tab = "12345678-1234-1234-1234-123456789012"
	dir := filepath.Join(root, "demo.runs")
	base := filepath.Join(root, "tab-jobs")
	for _, p := range []string{dir, base} {
		if e := private(p); e != nil {
			t.Fatal(e)
		}
	}
	t.Setenv("RELAY_PANE_ID", tab)
	j := tabJob{runLink: runLink{"demo", "rlsh-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}, ID: "rlsh-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tab: tab, Host: "origin", Directory: "/tmp", At: "2026-01-02T03:04:05Z"}
	b, _ := json.Marshal(j)
	if e := atomic(filepath.Join(base, j.ID), b, true); e != nil {
		t.Fatal(e)
	}
	host := "origin"
	count := 0
	page := ""
	rpc := func(tool string, args any) ([]byte, error) {
		switch tool {
		case "relay_workspace_context":
			return json.Marshal(map[string]string{"tab_id": tab, "host": host, "directory": "/tmp"})
		case "relay_workspace_request":
			req := args.(map[string]any)["request"].(map[string]any)
			if req["operation"] != "status" || req["job_id"] != j.ID {
				t.Fatal(req)
			}
			count++
			if count == 1 {
				return []byte(`{"result":{"job":{"job_id":"rlsh-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"running"}}}`), nil
			}
			return []byte(`{"result":{"job":{"job_id":"rlsh-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"exited","exit_code":7}}}`), nil
		case "relay_control_info":
			return json.Marshal(map[string]string{"instance": tab})
		case "relay_show":
			a := args.(map[string]any)
			if a["pane_id"] != tab || !panePattern.MatchString(a["request_id"].(string)) {
				t.Fatal(a)
			}
			data, e := os.ReadFile(a["items"].([]string)[0])
			if e != nil {
				t.Fatal(e)
			}
			page = string(data)
			return []byte(`{"status":"shown"}`), nil
		default:
			t.Fatal(tool)
			return nil, nil
		}
	}
	view := func(want string, args ...string) {
		t.Helper()
		err := timeline(root, dir, Goal{Name: "demo", Intent: "<script>alert(1)</script>"}, []Attempt{{ID: "aa", Label: "ok", Command: "SECRET"}}, "view", args, rpc)
		if err != nil || !strings.Contains(page, want) || strings.Contains(page, "SECRET") || strings.Contains(page, "<script>") {
			t.Fatal(err, want, page)
		}
	}
	view("checked · running", j.ID)
	var o observation
	if e := read(filepath.Join(root, "observations", j.ID), &o); e != nil {
		t.Fatal(e)
	}
	view("STALE · cached · running · observed " + o.At)
	host = "changed"
	view("STALE · refresh unavailable · running · observed "+o.At, j.ID)
	host = "origin"
	view("checked · exit 7", j.ID)
	if count != 2 {
		t.Fatal(count)
	}
}
