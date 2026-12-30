package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Older desktops can pin a process before its rollout path exists. Never
// change their receipt. Corroborate that pin from Relay's live binding and
// the first local turn, keeping only hashes and provenance in the journal.
type processPin struct {
	Pane     string `json:"pane_id"`
	Session  string `json:"session_id"`
	PID      int    `json:"process_id"`
	Start    uint64 `json:"process_start"`
	Provider string
	Config   string `json:"config_dir"`
}

type localTurn struct {
	Pin                                     processPin
	Request, Brief, Model, PrefixSHA256, At string
}

func (m mission) canReadTurn(r receipt) bool {
	return r.Provider.Status == "unknown" && m.matchesTurnPin(r)
}

func (m mission) matchesTurnPin(r receipt) bool {
	p := r.Pin
	return r.Created.Status == "created" && m.Host == "This Mac" && m.Provider == "codex" && r.State == "started" && r.Started.Status == "submitted" &&
		!r.Provider.Admitted && r.First.Model == "" && r.First.Session == "" && r.First.Match == nil && !r.First.Output &&
		r.Bound.Status == "bound" && r.Bound.Account == m.Account && p.Provider == m.Provider && p.Pane == r.Created.Pane &&
		p.Session == r.Bound.Session && panePattern.MatchString(p.Session) && p.PID > 0 && p.Start > 0 && p.PID == r.Bound.PID &&
		p.Start == r.Bound.Start && p.Config == "" && r.Bound.Config == "" && r.Request.Config == ""
}

func (m mission) savedTurn(dir string, r receipt) (string, error) {
	// Exit is compatible with a previously pinned proof. Never use an
	// exited receipt to collect a new proof from a live process.
	if (r.Provider.Status != "unknown" && r.Provider.Status != "exited") || !m.matchesTurnPin(r) {

		return "unconfirmed", nil
	}
	var v localTurn
	if err := read(filepath.Join(dir, "local-turn"), &v); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "unconfirmed", nil
		}
		return "", err
	}
	_, stampErr := time.Parse(time.RFC3339Nano, v.At)
	digest, digestErr := hex.DecodeString(v.PrefixSHA256)
	if v.Pin != r.Pin || v.Request != m.ID || v.Brief != m.Digest || v.Model != m.Model || stampErr != nil || digestErr != nil || len(digest) != sha256.Size {
		return "", errors.New("local turn proof does not match launch")
	}
	return "admitted-local", nil
}

func (m mission) readTurn(dir string, r receipt, rpc relayRPC) error {
	if state, err := m.inspect(r); err != nil || state != "unconfirmed" || !m.canReadTurn(r) || r.Request.Brief != filepath.Join(dir, "brief") {
		return errors.New("incomplete Codex launch pin")
	}
	b, err := rpc("relay_agent_binding", map[string]string{"pane_id": r.Pin.Pane})
	if err != nil {
		return err
	}
	var v struct {
		Status  string
		Pane    string `json:"pane_id"`
		Binding struct {
			Producer processPin
			Session  string `json:"session_id"`
			Path     string `json:"transcript_path"`
		}
	}
	if json.Unmarshal(b, &v) != nil || v.Status != "bound" || v.Pane != r.Pin.Pane {
		return errors.New("no live binding")
	}
	pin := v.Binding.Producer
	if pin.Session != "" && pin.Session != v.Binding.Session {
		return errors.New("conflicting live sessions")
	}
	pin.Session = v.Binding.Session
	if pin != r.Pin {
		return errors.New("live Codex identity changed")
	}
	path := v.Binding.Path
	if path == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root := filepath.Join(home, ".codex", "sessions")
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != path || !strings.HasPrefix(path, root+"/") || !strings.HasSuffix(path, "-"+pin.Session+".jsonl") {
		return errors.New("unexpected Codex transcript path")
	}
	brief := filepath.Join(home, ".relay", "briefs", m.Digest+".md")
	for _, file := range []string{brief, filepath.Join(dir, "brief")} {
		data, e := os.ReadFile(file)
		if e != nil || reportDigest(data) != m.Digest {
			return errors.New("launch brief changed")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if info, e := f.Stat(); e != nil || !info.Mode().IsRegular() {
		return errors.New("invalid transcript")
	}
	digest, err := m.firstCodexOutput(f, pin.Session, brief)
	if err != nil || digest == "" {
		return err
	}
	data, err := json.Marshal(localTurn{pin, m.ID, m.Digest, m.Model, digest, time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return err
	}
	return atomic(filepath.Join(dir, "local-turn"), data, true)
}

func (m mission) firstCodexOutput(f io.Reader, session, brief string) (string, error) {
	const limit = 4 << 20
	prompt := "Your brief from the user is in the file " + brief + " (readable only by this account). Read that whole file now and follow it as your instructions for this session. Relay kept it off the command line so that other users of this host cannot read it."
	bounded := &io.LimitedReader{R: f, N: limit}
	in := bufio.NewReaderSize(bounded, limit)
	h := sha256.New()
	var meta, model, contextSeen, user bool
	invalid := errors.New("Codex first turn differs from pinned assignment")
	for {
		line, err := in.ReadSlice('\n')
		if err == io.EOF && bounded.N == 0 {
			return "", errors.New("first turn exceeds inspection limit")
		}
		if err == io.EOF {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		h.Write(line)
		var row struct {
			Type    string
			Payload json.RawMessage
		}
		if json.Unmarshal(line, &row) != nil {
			return "", invalid
		}
		if row.Type != "session_meta" && row.Type != "turn_context" && row.Type != "response_item" {
			continue
		}
		var p struct {
			ID, Cwd, Model, Type, Role string
			Content                    json.RawMessage
		}
		if json.Unmarshal(row.Payload, &p) != nil {
			return "", invalid
		}
		switch row.Type {
		case "session_meta":
			if meta || p.ID != session || p.Cwd != m.Dir {
				return "", invalid
			}
			meta = true
		case "turn_context":
			if !meta || model || p.Model != m.Model {
				return "", invalid
			}
			model = true
		case "response_item":
			if p.Type != "message" || (p.Role != "user" && p.Role != "assistant") {
				continue
			}
			var parts []struct{ Type, Text string }
			if !model || json.Unmarshal(p.Content, &parts) != nil || len(parts) == 0 {
				return "", invalid
			}
			if p.Role == "user" {
				if user {
					return "", invalid
				}
				if !contextSeen && len(parts) == 2 && parts[0].Type == "input_text" && parts[1].Type == "input_text" && strings.HasPrefix(parts[0].Text, "# AGENTS.md instructions") && strings.HasPrefix(parts[1].Text, "<environment_context>") {
					contextSeen = true
					continue
				}
				if len(parts) != 1 || parts[0].Type != "input_text" || parts[0].Text != prompt {
					return "", invalid
				}
				user = true
				continue
			}
			if !user || parts[0].Type != "output_text" || len(bytes.TrimSpace([]byte(parts[0].Text))) == 0 {
				return "", invalid
			}
			return fmt.Sprintf("%x", h.Sum(nil)), nil
		}
	}
}
