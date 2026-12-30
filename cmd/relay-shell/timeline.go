package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Cache only validated receipt metadata. Never replay a submission to fill a gap.
type observation struct {
	Job       tabJob
	At, State string
}

func (j tabJob) note(root, state string) error {
	dir := filepath.Join(root, "observations")
	err := private(dir)
	if err == nil {
		b, _ := json.Marshal(observation{j, time.Now().UTC().Format(time.RFC3339Nano), state})
		err = atomic(filepath.Join(dir, j.ID), b, false)
	}
	return err
}

type event struct{ At, ID, Title, Detail, Link string }
type history struct {
	Goal, Header, AsOf string
	Entries            []event
}

func (h *history) add(at, id, title, body, link string) {
	h.Entries = append(h.Entries, event{clean(at), id, clean(title), clean(body), link})
}

func (j tabJob) snapshotStatus(root string, refresh bool, rpc relayRPC) (string, error) {
	path := filepath.Join(root, "observations", j.ID)
	flag := "STALE · cached"
	var failure error
	if refresh {
		host, err := target(rpc, j.Tab, j.Directory)
		if err == nil && host == j.Host {
			_, err = j.lookup(root, rpc, 0)
		} else {
			err = errors.New("target unavailable or changed")
		}
		failure = err
		flag = "STALE · refresh unavailable"
	}
	var o observation
	err := read(path, &o)
	if err != nil || o.Job != j {
		if refresh {
			return "STALE · no matching observation", errors.New("job status unavailable")
		}
		return "no confirmed status", nil
	}
	if refresh && failure == nil {
		flag = "checked"
	}
	return fmt.Sprintf("%s · %s · observed %s", flag, o.State, o.At), failure
}

func (h *history) jobs(root, refresh string, rpc relayRPC) error {
	dir := filepath.Join(root, "tab-jobs")
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	found := refresh == ""
	for _, f := range files {
		if !keyPattern.MatchString(f.Name()) {
			continue
		}
		j, err := readJob(dir, f.Name())
		if err != nil {
			return err
		}
		if j.Goal != h.Goal {
			continue
		}
		check := refresh == j.ID
		state, e := j.snapshotStatus(root, check, rpc)
		if check {
			found = true
			if e != nil {
				fmt.Fprintln(os.Stderr, "job refresh:", clean(e.Error()))
			}
		}
		h.add(j.At, j.ID, "Job · "+j.Host+" · "+state, fmt.Sprintf("%s · tab %s · %s · run %s · work recover %s", j.ID, j.Tab, j.Directory, j.Run, j.ID), "")
	}
	if !found {
		return errors.New("unknown job for this goal")
	}
	return nil
}

func fileDate(path string) string {
	f, e := os.Stat(path)
	if e != nil {
		return "unknown"
	}
	return f.ModTime().UTC().Format(time.RFC3339Nano)
}
func (h *history) agents(root string) error {
	base := filepath.Join(root, "agents")
	files, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		if !panePattern.MatchString(f.Name()) {
			continue
		}
		dir := filepath.Join(base, f.Name())
		var m assignment
		file := filepath.Join(dir, "mission")
		if e := read(file, &m); errors.Is(e, os.ErrNotExist) {
			continue
		} else if e != nil || m.ID != f.Name() {
			return errors.New("invalid mission")
		}
		if m.Goal != h.Goal {
			continue
		}
		r, state, e := localReceipt(dir, m.mission)
		if e != nil {
			state = "unconfirmed"
		}
		body := fmt.Sprintf("%s · checkpoint %s · pane %s · binding %s · admission %s · STALE receipt %s · agent show %s", m.ID, m.Key, r.Created.Pane, r.Bound.Status, state, fileDate(filepath.Join(dir, "receipt")), m.ID)
		result := filepath.Join(dir, "result")
		b, e := os.ReadFile(result)
		if errors.Is(e, os.ErrNotExist) {
			body += " · report missing"
		} else if e != nil {
			return e
		} else {
			if e = m.validateReport(b); e != nil {
				return e
			}
			h.add(fileDate(result), "report-"+m.ID, "Report · "+m.ID, reportDigest(b)+" · "+string(b), m.ID)
			body += " · report saved"
		}
		h.add(fileDate(file), m.ID, m.Provider+" · "+m.Host, body, "")
	}
	return nil
}

func timeline(root, dir string, g Goal, runs []Attempt, op string, args []string, rpc relayRPC) error {
	refresh := ""
	if len(args) > 1 {
		return errors.New("expected at most one job ID")
	}
	if len(args) == 1 {
		refresh = args[0]
		if !keyPattern.MatchString(refresh) {
			return errors.New("invalid job ID")
		}
	}
	d, e := loadDecision(dir)
	if e != nil {
		return e
	}
	if _, e = selectedEvidence(d, runs); e != nil {
		return e
	}
	h := history{Goal: g.Name, Header: clean(fmt.Sprintf("%s · %s · budget %d ms · %s", g.Name, d.State, g.Budget, g.Intent))}
	if d.At != "" {
		body := strings.TrimSpace(d.Next + " " + d.Reason)
		if d.Evidence != "" {
			body += fmt.Sprintf(" · %s @%s · decision budget %d ms", d.Verdict, d.Evidence, d.Budget)
		}
		h.add(d.At, "decision", "Decision · "+d.State, body, d.Evidence)
	}
	for _, a := range runs {
		h.add(a.At, a.ID, a.Label+" · "+verdict(g, a), fmt.Sprintf("@%s · %d ms · exit %d · stages %s · %s · run %s", a.ID, a.Millis, a.Exit, a.Pipeline, a.Dir, a.Run), "")
	}
	e = eachReview(dir, g, runs, func(r review) {
		h.add(r.At, "review-"+r.Request, "Verification · "+r.Decision+" by "+r.Verifier, r.Request+" · "+r.Reason+" · "+r.Verdict+" @"+r.Evidence, r.Evidence)
	})
	if e != nil {
		return e
	}
	if e = h.agents(root); e != nil {
		return e
	}
	if e = h.jobs(root, refresh, rpc); e != nil {
		return e
	}
	h.AsOf = time.Now().UTC().Format(time.RFC3339)
	sort.SliceStable(h.Entries, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339Nano, h.Entries[i].At)
		b, _ := time.Parse(time.RFC3339Nano, h.Entries[j].At)
		return a.After(b)
	})
	if op == "timeline" {
		fmt.Println(h.Header, "· snapshot", h.AsOf)
		for _, x := range h.Entries {
			fmt.Println(x.At, x.Title)
			fmt.Println("  ", x.Detail)
		}
		return nil
	}
	return h.open(dir, rpc)
}

var historyPage = template.Must(template.New("history").Parse(`<!doctype html>
<meta charset=utf-8><meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>{{.Goal}} · rlsh</title>
<style>
:root{color-scheme:light dark;font:15px/1.48 system-ui;overflow-wrap:anywhere}
body{max-width:48rem;margin:auto;padding:1.4rem}
small,time{font:12px ui-monospace,monospace;opacity:.76}
h1{font-size:1.35rem;margin:.5rem 0} h2{font-size:1rem;margin:.25rem 0}
a{color:light-dark(#006466,#7fe1c7)} nav a{display:block;padding:.2rem 0}
article{border-top:1px solid #8886;padding:1rem 0}
:target{background:#45ccab22}nav{margin:1rem 0}
</style>
<small>RLSH / SNAPSHOT · {{.AsOf}}</small><h1>{{.Header}}</h1>
This page does not update. Check a job with <code>work view JOB_ID</code>.
<nav id="index">{{range .Entries}}<a href="#e-{{.ID}}">{{.Title}}</a>{{end}}</nav>
{{range .Entries}}<article id="e-{{.ID}}"><time>{{.At}}</time><h2>{{.Title}}</h2>
<div>{{.Detail}}</div>{{if .Link}}<a href="#e-{{.Link}}">Supporting record</a> · {{end}}<a href="#index">Index</a></article>{{end}}`))

func (h history) open(dir string, rpc relayRPC) error {
	pane := os.Getenv("RELAY_PANE_ID")
	if !panePattern.MatchString(pane) {
		return errors.New("work view requires a Relay pane, use work timeline")
	}
	var buf bytes.Buffer
	if e := historyPage.Execute(&buf, h); e != nil {
		return e
	}
	path := filepath.Join(dir, "timeline.html")
	if e := atomic(path, buf.Bytes(), false); e != nil {
		return e
	}
	fmt.Println(path)
	b, e := rpc("relay_control_info", map[string]string{})
	if e != nil {
		return e
	}
	var info struct{ Instance string }
	if json.Unmarshal(b, &info) != nil || !panePattern.MatchString(info.Instance) {
		return errors.New("missing Relay instance")
	}
	id, e := requestUUID()
	if e != nil {
		return e
	}
	b, e = rpc("relay_show", map[string]any{"instance": info.Instance, "pane_id": pane, "request_id": id, "items": []string{path}})
	if e != nil {
		return e
	}
	var reply struct{ Status string }
	if json.Unmarshal(b, &reply) != nil || reply.Status != "shown" {
		return errors.New("Relay did not confirm showing the timeline")
	}
	return nil
}
