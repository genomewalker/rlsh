package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalTurnRecovery(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	m, r := sampleReceipt(t)
	brief := []byte("only this task")
	m.Digest = reportDigest(brief)
	dir := filepath.Join(home, "agent")
	copyPath := filepath.Join(home, ".relay", "briefs", m.Digest+".md")
	file := filepath.Join(home, ".codex", "sessions", "rollout-"+m.ID+".jsonl")
	write := func(path string, b []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r.Request.Brief = filepath.Join(dir, "brief")
	r.Request.Digest = m.Digest
	write(r.Request.Brief, brief)
	write(copyPath, brief)
	r.State, r.Started.Status = "started", "submitted"
	r.Provider.Status, r.Provider.Admitted, r.Provider.Model = "unknown", false, ""
	r.First.Session, r.First.Match, r.First.Output = "", nil, false
	r.Bound.Session, r.Bound.PID, r.Bound.Start = m.ID, 42, 99
	r.Pin = processPin{r.Created.Pane, m.ID, 42, 99, "codex", ""}
	raw, _ := json.Marshal(r)
	write(filepath.Join(dir, "receipt"), raw)
	prompt := "Your brief from the user is in the file " + copyPath + " (readable only by this account). Read that whole file now and follow it as your instructions for this session. Relay kept it off the command line so that other users of this host cannot read it."
	transcript := `{"type":"session_meta","payload":{"id":"` + m.ID + `","cwd":"/tmp"}}
{"type":"turn_context","payload":{"model":"sol"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + prompt + `"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ready"}]}}
`
	live := r.Pin
	path := file
	calls := 0
	rpc := func(name string, args any) ([]byte, error) {
		calls++
		if name != "relay_agent_binding" || args.(map[string]string)["pane_id"] != r.Pin.Pane {
			t.Fatal(name, args)
		}
		return json.Marshal(map[string]any{"status": "bound", "pane_id": r.Pin.Pane, "binding": map[string]any{"session_id": m.ID, "producer": live, "transcript_path": path}})
	}
	for i, change := range []func(*receipt){
		func(a *receipt) { a.Pin.Start++ }, func(a *receipt) { a.Pin.PID++ }, func(a *receipt) { a.Provider.Status = "refused" },
		func(a *receipt) { a.Pin.Config = "/other" }, func(a *receipt) { a.Bound.Account = "different" }, func(a *receipt) { a.Latest.Model = "other" },
		func(a *receipt) { a.Request.Brief = "/different" }, func(a *receipt) { a.Latest.Status = "mismatch" },
	} {
		a := r
		change(&a)
		if m.readTurn(dir, a, rpc) == nil || calls != 0 {
			t.Fatal("unsafe receipt", i)
		}
	}
	write(file, []byte(transcript))
	live.Start++
	if m.readTurn(dir, r, rpc) == nil {
		t.Fatal("new process")
	}
	live = r.Pin
	path = filepath.Join(home, "rollout-"+m.ID+".jsonl")
	write(path, []byte(transcript))
	if m.readTurn(dir, r, rpc) == nil {
		t.Fatal("outside session store")
	}
	path = file
	write(copyPath, []byte("altered"))
	if m.readTurn(dir, r, rpc) == nil {
		t.Fatal("changed private copy")
	}
	write(copyPath, brief)
	for _, needle := range []string{m.ID, "/tmp", "sol", prompt, "output_text"} {
		write(file, []byte(strings.Replace(transcript, needle, "other", 1)))
		if m.readTurn(dir, r, rpc) == nil {
			t.Fatal("changed turn", needle)
		}
	}
	write(file, []byte(strings.Split(transcript, `"role":"assistant"`)[0]))
	if err := m.readTurn(dir, r, rpc); err != nil {
		t.Fatal(err)
	}
	if _, s, e := localReceipt(dir, m); s != "unconfirmed" || e != nil {
		t.Fatal(s, e)
	}
	write(file, []byte(transcript))
	if err := m.readTurn(dir, r, rpc); err != nil {
		t.Fatal(err)
	}
	if _, s, e := localReceipt(dir, m); s != "admitted-local" || e != nil {
		t.Fatal(s, e)
	}
	var proof localTurn
	proofPath := filepath.Join(dir, "local-turn")
	if err := read(proofPath, &proof); err != nil || proof.PrefixSHA256 != reportDigest([]byte(transcript)) {
		t.Fatal(err, proof)
	}
	ended := r
	ended.Provider.Status = "exited"
	if m.canReadTurn(ended) {
		t.Fatal("live collection after exit")
	}
	if state, err := m.savedTurn(dir, ended); state != "admitted-local" || err != nil {
		t.Fatal(state, err)
	}
	ended.Pin.Start++
	if state, _ := m.savedTurn(dir, ended); confirmed(state) {
		t.Fatal("changed pin after exit")
	}
	proof.Pin.PID++
	bad, _ := json.Marshal(proof)
	write(proofPath, bad)
	if _, s, e := localReceipt(dir, m); confirmed(s) || e == nil {
		t.Fatal(s, e)
	}
}
