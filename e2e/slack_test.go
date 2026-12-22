package e2e

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/slack"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func TestSlackFake(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.slack.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "slack", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	other := e.run(e.fork("base", "b").Name, "")

	for _, r := range []runOut{a, other} {
		if len(r.Blocked) != 0 {
			t.Fatalf("fork %s blocked %v", r.Fork, r.Blocked)
		}
		var trace []string
		for _, c := range serviceCalls(t, filepath.Join(r.Dir, "calls.jsonl"), "slack") {
			line := c.Method + " " + c.Path + " " + strconv.Itoa(c.Status)
			if m, ok := c.Response.(map[string]any); ok {
				if m["ok"] != true {
					t.Fatalf("fork %s: %s failed: %v", r.Fork, c.Path, m)
				}
				if ts, ok := m["ts"].(string); ok {
					line += " " + ts
				}
			}
			trace = append(trace, line)
		}
		got := strings.Join(trace, "\n")
		for _, w := range []string{
			"GET /oauth/v2/authorize 302\nPOST /api/oauth.v2.access 200",
			"POST /api/conversations.join 200\nPOST /api/chat.postMessage 200 1767603603.000001\nPOST /api/chat.postMessage 200 1767603603.000002",
			"POST /api/files.getUploadURLExternal 200\nPOST /upload/v1/F0000000001 200\nPOST /api/files.completeUploadExternal 200\nPOST /api/chat.update 200 1767603603.000001",
			"POST /services/T0000000001/B0000000003/doppel000000000000000003 200\nPOST /services/T0000000001/B0000000002/doppel000000000000000002 200",
			"POST /api/chat.delete 200 1767603603.000001",
		} {
			if !strings.Contains(got, w) {
				t.Fatalf("fork %s: Slack calls\n%s\nlack\n%s", r.Fork, got, w)
			}
		}
		if !strings.Contains(r.Output, `GET /slack/oauth?`) || !strings.Contains(r.Output, `{"team":"Acme","webhook_channel":"#ops"}`) {
			t.Fatalf("fork %s output:\n%s", r.Fork, r.Output)
		}
	}
	var stored []string
	for _, table := range e.dump(filepath.Join(e.store, "forks", a.Fork, "state")) {
		if table.Name == "installs" {
			for _, row := range table.Rows {
				stored = append(stored, row["webhook_url"].(string))
			}
		}
	}
	if strings.Join(stored, " ") != "http://doppel-fake-slack/services/T0000000001/B0000000003/doppel000000000000000003" {
		t.Fatalf("stored webhook: %v", stored)
	}
	if d := e.diff(a.Fork, other.Fork); !d.Equal || len(d.Database) != 0 {
		t.Fatalf("the same code must give an empty diff: %+v", d)
	}

	calls, err := record.Load(filepath.Join(a.Dir, "calls.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var posted []string
	for _, c := range calls {
		if section, items, ok := slack.Kind.Entries(c); ok && section == "messages" {
			for _, m := range items {
				posted = append(posted, mustJSON(t, m))
			}
		}
	}
	want := []string{
		`{"blocks":[{"text":{"text":"*api* ` + "`v1.4.0`" + ` is deploying","type":"mrkdwn"},"type":"section"}],"channel":"#deploys","icon":":rocket:","text":"api v1.4.0 is deploying","username":"Deploy bot","via":"api"}`,
		`{"channel":"#deploys","text":"Started by bob@acme.test","thread":"1767603603.000001","via":"api"}`,
		`{"channel":"#deploys","text":"Your deploy of api started","via":"api","visible_to":"U0000000002"}`,
		`{"channel":"#deploys","files":[{"name":"api-v1.4.0.md","size":23,"title":"Changelog"}],"text":"Changelog","thread":"1767603603.000001","via":"api"}`,
		`{"channel":"#ops","text":"Deployed api v1.4.0","via":"webhook"}`,
		`{"attachments":[{"color":"warning","text":"1 pod"}],"channel":"#ops","text":"Alert: api restarted","via":"webhook"}`,
	}
	if len(posted) != 13 || strings.Join(posted[:6], "\n") != strings.Join(want, "\n") {
		t.Fatalf("messages (%d)\n%s\nwant first\n%s", len(posted), strings.Join(posted, "\n"), strings.Join(want, "\n"))
	}
	if posted[12] != `{"channel":"@ada","text":"api v1.4.0 was rolled back","via":"api"}` {
		t.Fatalf("last message %s", posted[12])
	}

	changed := fixtureApp(t, "slack", "notifier/server.mjs", "`${service} ${version} is deploying`,", "`${service} ${version} is shipping`,")
	c := e.run(e.fork("base", "c").Name, changed)
	d := e.diff(a.Fork, c.Fork)
	if d.Equal || len(d.Calls)+len(d.Database)+len(d.Responses)+len(d.Blocked)+len(d.Emails) != 0 {
		t.Fatalf("only messages may differ: %+v", d)
	}
	equal, messages := e.section(a.Fork, c.Fork, "messages")
	if equal || len(messages) != 2 {
		t.Fatalf("want the two announcements changed: %v", messages)
	}
	for _, m := range messages {
		fields := mustJSON(t, m["fields"])
		if m["change"] != "changed" || !strings.Contains(fields, `"text"`) || !strings.Contains(fields, "is shipping") || m["a"].(map[string]any)["channel"] != "#deploys" {
			t.Fatalf("messages: %v", messages)
		}
	}
	out, err := exec.Command(bin, "diff", a.Fork, c.Fork, "--format", "markdown", "--config", filepath.Join(e.app, e.b.config), "--store", e.store).Output()
	if ex, ok := err.(*exec.ExitError); !ok || ex.ExitCode() != 1 {
		t.Fatalf("markdown report: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "## Messages sent") || !strings.Contains(string(out), "#deploys") {
		t.Fatalf("Markdown report:\n%s", out)
	}
}

func TestSlackMessagesSection(t *testing.T) {
	t.Parallel()
	b := backend{"sqlite", "doppel.slack.json"}
	e := &env{t: t, b: b, app: fixtureApp(t, "slack", "", "", ""), store: filepath.Join(t.TempDir(), "store")}
	e.snapshot("base")
	a := e.run(e.fork("base", "a").Name, "")
	quiet := fixtureApp(t, "slack", "notifier/scenario.mjs", `await api("POST", "/deploys/1/rollback");`, "")
	q := e.run(e.fork("base", "q").Name, quiet)
	_, messages := e.section(a.Fork, q.Fork, "messages")
	if len(messages) != 1 || messages[0]["change"] != "only_in_a" {
		t.Fatalf("want the rollback DM only in a: %v", messages)
	}
	dm := messages[0]["a"].(map[string]any)
	if dm["channel"] != "@ada" || dm["text"] != "api v1.4.0 was rolled back" || dm["via"] != "api" {
		t.Fatalf("dm: %v", dm)
	}
}
