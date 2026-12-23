package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/s3"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func objects(t *testing.T, dir string) map[string]bool {
	t.Helper()
	got, err := s3.Objects(filepath.Join(dir, "fakes", "s3"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for k := range got {
		out[k] = true
	}
	return out
}

func (e *env) runScenario(fork, scenario string) runOut {
	e.t.Helper()
	out, code := e.doppel("run", fork, "--scenario", scenario)
	var r runOut
	if err := json.Unmarshal(out, &r); err != nil || code != 0 || !r.OK {
		e.t.Fatalf("run %s --scenario %s: exit %d %s", fork, scenario, code, out)
	}
	return r
}

func TestS3StateAcrossSnapshotAndForks(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		script, err := os.ReadFile(filepath.Join("..", "internal", "fakes", "s3", "testdata", "sdk.mjs"))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(e.app, "s3-sdk.mjs"), script)
		writeTestFile(t, filepath.Join(e.app, "seed-s3.mjs"), []byte(`import { PutObjectCommand, S3Client } from "@aws-sdk/client-s3";
const s3 = new S3Client({ endpoint: process.env.S3_ENDPOINT, forcePathStyle: true });
await s3.send(new PutObjectCommand({ Bucket: "invoices", Key: "seed/terms.txt", Body: "Booking terms\n", ContentType: "text/plain" }));
`))
		editConfig(t, e.app, b.config, func(c map[string]any) {
			c["snapshot"].(map[string]any)["seed"] = []any{[]string{"node", "seed-s3.mjs"}}
			c["scenarios"].(map[string]any)["s3-sdk"] = map[string]any{"command": []string{"node", "s3-sdk.mjs"}}
		})
		snap := e.snapshot("base")
		if got := objects(t, snap.Path); len(got) != 1 || !got["s3://invoices/seed/terms.txt"] {
			t.Fatalf("the seed's object must be in the snapshot: %v", got)
		}
		a, same := e.fork("base", "a"), e.fork("base", "same")
		r := e.runScenario(a.Name, "s3-sdk")
		e.runScenario(same.Name, "s3-sdk")
		if d := e.diff(a.Name, same.Name); !d.Equal || d.Files == nil || len(d.Files) != 0 {
			t.Fatalf("the same SDK calls on two forks: %+v", d)
		}
		got := objects(t, a.Path)
		if !got["s3://invoices/seed/terms.txt"] || !got["s3://sdk-test/docs/stream.txt"] || !got["s3://sdk-test/docs/multipart.txt"] || len(got) != 11 {
			t.Fatalf("fork a's objects: %v", got)
		}
		if snapNow := objects(t, snap.Path); len(snapNow) != 1 {
			t.Fatalf("a run changed the snapshot's objects: %v", snapNow)
		}

		calls, err := record.Load(filepath.Join(r.Dir, "calls.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var s3Calls []record.Call
		for _, c := range calls {
			if c.Service == "s3" {
				s3Calls = append(s3Calls, c)
			}
		}
		if len(s3Calls) < 30 || r.Calls["s3"] != len(s3Calls) || s3Calls[0].Method != "PUT" || s3Calls[0].Path != "/sdk-test/" {
			t.Fatalf("s3 calls: %d %v", len(s3Calls), r.Calls)
		}
		for _, c := range s3Calls {
			if req, _ := c.Request.(map[string]any); c.Method == "PUT" && c.Path == "/sdk-test/docs/hello.json" && (req["sha256"] == nil || req["size"] == nil) {
				t.Fatalf("an upload is recorded by size and hash: %+v", c)
			}
		}
		if _, err := os.Stat(filepath.Join(r.Dir, "stray.jsonl")); err == nil {
			t.Fatal("the SDK's signed requests were treated as strays")
		}

		e.run(a.Name, "")
		if after := objects(t, a.Path); len(after) != 12 {
			t.Fatalf("the booking's invoice joins fork a's objects: %v", after)
		}
		if other := objects(t, same.Path); len(other) != 11 {
			t.Fatalf("fork same saw fork a's run: %v", other)
		}
	})
}

func TestS3MultipartUploads(t *testing.T) {
	t.Parallel()
	b := backends[0]
	e := newEnv(t, b)
	const scenarioScript = `import { strict as assert } from "node:assert";
import { createHash } from "node:crypto";
import {
  AbortMultipartUploadCommand, CompleteMultipartUploadCommand, CreateMultipartUploadCommand,
  S3Client, UploadPartCommand,
} from "@aws-sdk/client-s3";

const md5 = (s) => createHash("md5").update(s).digest();
const wantUploadId = (key, seq = 1) =>
  "doppel-upload-" + createHash("sha256").update("invoices/" + key).digest("hex").slice(0, 12) + "-" + String(seq).padStart(6, "0");

async function multipartPut(s3, Key, p1, p2) {
  const init = await s3.send(new CreateMultipartUploadCommand({ Bucket: "invoices", Key, ContentType: "text/plain" }));
  assert.equal(init.UploadId, wantUploadId(Key));
  const up1 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 1, Body: p1 }));
  const up2 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 2, Body: p2 }));
  const done = await s3.send(new CompleteMultipartUploadCommand({
    Bucket: "invoices",
    Key,
    UploadId: init.UploadId,
    MultipartUpload: { Parts: [{ PartNumber: 1, ETag: up1.ETag }, { PartNumber: 2, ETag: up2.ETag }] },
  }));
  const wantETag = '"' + md5(Buffer.concat([md5(p1), md5(p2)])).toString("hex") + '-2"';
  assert.equal(done.ETag, wantETag);
  return { uploadId: init.UploadId, etag: done.ETag };
}

const pathClient = new S3Client({
  endpoint: process.env.S3_ENDPOINT,
  forcePathStyle: true,
  region: "us-east-1",
  credentials: { accessKeyId: "doppel", secretAccessKey: "doppel-secret" },
});
const vhostClient = new S3Client({
  region: "us-east-1",
  credentials: { accessKeyId: "doppel", secretAccessKey: "doppel-secret" },
});

const a = await multipartPut(pathClient, "mp/path.txt", "part-one\n", "PART_TWO_GOOD\n");
const v = await multipartPut(vhostClient, "mp/vhost.txt", "vhost-1\n", "vhost-2\n");

if (process.env.EXTRA_ABORT === "1") {
  const ab = await pathClient.send(new CreateMultipartUploadCommand({ Bucket: "invoices", Key: "mp/aborted.txt" }));
  await pathClient.send(new UploadPartCommand({ Bucket: "invoices", Key: "mp/aborted.txt", UploadId: ab.UploadId, PartNumber: 1, Body: "temp" }));
  await pathClient.send(new AbortMultipartUploadCommand({ Bucket: "invoices", Key: "mp/aborted.txt", UploadId: ab.UploadId }));
}

if (process.env.EXTRA_PENDING === "1") {
  const pend = await pathClient.send(new CreateMultipartUploadCommand({ Bucket: "invoices", Key: "mp/pending.txt", ContentType: "text/plain" }));
  await pathClient.send(new UploadPartCommand({ Bucket: "invoices", Key: "mp/pending.txt", UploadId: pend.UploadId, PartNumber: 1, Body: "PENDING_GOOD\n" }));
}

console.log(JSON.stringify({ ok: true, a, v }));
`
	writeTestFile(t, filepath.Join(e.app, "mp-scenario.mjs"), []byte(scenarioScript))
	writeTestFile(t, filepath.Join(e.app, "mp-abort.mjs"), []byte(strings.Replace(scenarioScript, `if (process.env.EXTRA_ABORT === "1")`, `if (true)`, 1)))
	writeTestFile(t, filepath.Join(e.app, "mp-pending.mjs"), []byte(strings.Replace(scenarioScript, `if (process.env.EXTRA_PENDING === "1")`, `if (true)`, 1)))
	editConfig(t, e.app, b.config, func(c map[string]any) {
		c["scenarios"].(map[string]any)["mp"] = map[string]any{"command": []string{"node", "mp-scenario.mjs"}}
		c["scenarios"].(map[string]any)["mp-abort"] = map[string]any{"command": []string{"node", "mp-abort.mjs"}}
		c["scenarios"].(map[string]any)["mp-pending"] = map[string]any{"command": []string{"node", "mp-pending.mjs"}}
	})
	e.snapshot("base")
	fa, fb, fc, fab := e.fork("base", "a").Name, e.fork("base", "b").Name, e.fork("base", "changed").Name, e.fork("base", "aborted").Name
	fpa, fpb := e.fork("base", "pending-a").Name, e.fork("base", "pending-b").Name

	e.runScenario(fa, "mp")
	e.runScenario(fb, "mp")
	stored, err := s3.Objects(filepath.Join(e.store, "forks", fa, "fakes", "s3"))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"s3://invoices/mp/path.txt":  "part-one\nPART_TWO_GOOD\n",
		"s3://invoices/mp/vhost.txt": "vhost-1\nvhost-2\n",
	} {
		obj, ok := stored[key]
		if !ok {
			t.Fatalf("missing completed multipart object %s", key)
		}
		gotBytes, err := os.ReadFile(obj.Blob)
		if err != nil || string(gotBytes) != want {
			t.Fatalf("%s content = %q (err=%v), want %q", key, string(gotBytes), err, want)
		}
	}
	if d := e.diff(fa, fb); !d.Equal || len(d.Files) != 0 || len(d.Calls) != 0 {
		t.Fatalf("same multipart upload on two forks must give empty diff: %+v", d)
	}

	changedApp := filepath.Join(t.TempDir(), "changed")
	if err := copyApp(e.app, changedApp, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, filepath.Join(changedApp, "mp-scenario.mjs"), "PART_TWO_GOOD", "PART_TWO_BAD!")
	out, code := e.doppel("run", fc, "--scenario", "mp", "--code", changedApp)
	if code != 0 {
		t.Fatalf("run changed: %d %s", code, out)
	}
	d := e.diff(fa, fc)
	if d.Equal || len(d.Files) != 1 || d.Files[0].Path != "s3://invoices/mp/path.txt" || !strings.Contains(d.Files[0].Text, "+PART_TWO_BAD!") || len(d.Calls) != 0 {
		t.Fatalf("want only assembled object file diff with zero calls diff: %+v", d)
	}

	e.runScenario(fab, "mp-abort")
	if objs := objects(t, filepath.Join(e.store, "forks", fab)); objs["s3://invoices/mp/aborted.txt"] {
		t.Fatalf("aborted upload must not leave object in files: %v", objs)
	}
	da := e.diff(fa, fab)
	if da.Equal || len(da.Files) != 0 || len(da.Calls) == 0 {
		t.Fatalf("abort difference should show in calls, not files: %+v", da)
	}

	e.runScenario(fpa, "mp-pending")
	pendingChanged := filepath.Join(t.TempDir(), "pending-changed")
	if err := copyApp(e.app, pendingChanged, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, filepath.Join(pendingChanged, "mp-pending.mjs"), "PENDING_GOOD", "PENDING_BAD!")
	if out, code := e.doppel("run", fpb, "--scenario", "mp-pending", "--code", pendingChanged); code != 0 {
		t.Fatalf("run pending-b: %d %s", code, out)
	}
	dp := e.diff(fpa, fpb)
	if dp.Equal || len(dp.Files) != 1 || !strings.HasPrefix(dp.Files[0].Path, "s3-upload://invoices/mp/pending.txt/") || !strings.Contains(dp.Files[0].Text, "+PENDING_BAD!") {
		t.Fatalf("unfinished multipart upload differences must appear in files diff: %+v", dp)
	}

	f1p := e.fork("base", "one-part").Name
	onePartApp := filepath.Join(t.TempDir(), "one-part")
	if err := copyApp(e.app, onePartApp, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, filepath.Join(onePartApp, "mp-scenario.mjs"),
		`const up1 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 1, Body: p1 }));
  const up2 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 2, Body: p2 }));
  const done = await s3.send(new CompleteMultipartUploadCommand({
    Bucket: "invoices",
    Key,
    UploadId: init.UploadId,
    MultipartUpload: { Parts: [{ PartNumber: 1, ETag: up1.ETag }, { PartNumber: 2, ETag: up2.ETag }] },
  }));
  const wantETag = '"' + md5(Buffer.concat([md5(p1), md5(p2)])).toString("hex") + '-2"';`,
		`if (Key !== "mp/path.txt") {
    const up1 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 1, Body: p1 }));
    const up2 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 2, Body: p2 }));
    const done = await s3.send(new CompleteMultipartUploadCommand({
      Bucket: "invoices",
      Key,
      UploadId: init.UploadId,
      MultipartUpload: { Parts: [{ PartNumber: 1, ETag: up1.ETag }, { PartNumber: 2, ETag: up2.ETag }] },
    }));
    const wantETag = '"' + md5(Buffer.concat([md5(p1), md5(p2)])).toString("hex") + '-2"';
    assert.equal(done.ETag, wantETag);
    return { uploadId: init.UploadId, etag: done.ETag };
  }
  const single = p1 + p2;
  const up1 = await s3.send(new UploadPartCommand({ Bucket: "invoices", Key, UploadId: init.UploadId, PartNumber: 1, Body: single }));
  const done = await s3.send(new CompleteMultipartUploadCommand({
    Bucket: "invoices",
    Key,
    UploadId: init.UploadId,
    MultipartUpload: { Parts: [{ PartNumber: 1, ETag: up1.ETag }] },
  }));
  const wantETag = '"' + md5(md5(single)).toString("hex") + '-1"';`)
	if out, code := e.doppel("run", f1p, "--scenario", "mp", "--code", onePartApp); code != 0 {
		t.Fatalf("run one-part: %d %s", code, out)
	}
	d1p := e.diff(fa, f1p)
	if d1p.Equal || len(d1p.Files) != 1 || d1p.Files[0].Path != "s3://invoices/mp/path.txt" || d1p.Files[0].A.ETag == d1p.Files[0].B.ETag {
		t.Fatalf("different part count with identical bytes must differ by ETag: %+v", d1p)
	}

	fpc := e.fork("base", "pending-chk").Name
	pendingChkApp := filepath.Join(t.TempDir(), "pending-chk")
	if err := copyApp(e.app, pendingChkApp, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	replaceIn(t, filepath.Join(pendingChkApp, "mp-pending.mjs"),
		`const pend = await pathClient.send(new CreateMultipartUploadCommand({ Bucket: "invoices", Key: "mp/pending.txt", ContentType: "text/plain" }));
  await pathClient.send(new UploadPartCommand({ Bucket: "invoices", Key: "mp/pending.txt", UploadId: pend.UploadId, PartNumber: 1, Body: "PENDING_GOOD\n" }));`,
		`const pend = await pathClient.send(new CreateMultipartUploadCommand({ Bucket: "invoices", Key: "mp/pending.txt", ContentType: "text/plain", ChecksumAlgorithm: "SHA256" }));
  await pathClient.send(new UploadPartCommand({ Bucket: "invoices", Key: "mp/pending.txt", UploadId: pend.UploadId, PartNumber: 1, Body: "PENDING_GOOD\n", ChecksumAlgorithm: "SHA256" }));`)
	if out, code := e.doppel("run", fpc, "--scenario", "mp-pending", "--code", pendingChkApp); code != 0 {
		t.Fatalf("run pending-chk: %d %s", code, out)
	}
	dpc := e.diff(fpa, fpc)
	var sawMarkerDiff bool
	for _, fd := range dpc.Files {
		if strings.HasPrefix(fd.Path, "s3-upload://invoices/mp/pending.txt/") && !strings.HasSuffix(fd.Path, "/part-00001") && fd.A != nil && fd.B != nil && fd.A.Checksum != fd.B.Checksum {
			sawMarkerDiff = true
		}
	}
	if dpc.Equal || !sawMarkerDiff {
		t.Fatalf("unfinished upload checksum algorithm difference must appear in files diff: %+v", dpc)
	}
}

// A change to how a file is uploaded shows beside the file in every report, and nothing else does.
func TestS3UploadSettingsInReports(t *testing.T) {
	t.Parallel()
	b := backends[0]
	e := newEnv(t, b)
	const script = `import { gzipSync } from "node:zlib";
import { CompleteMultipartUploadCommand, CreateMultipartUploadCommand, PutObjectCommand, S3Client, UploadPartCommand } from "@aws-sdk/client-s3";
const s3 = new S3Client({ region: "us-east-1", credentials: { accessKeyId: "doppel", secretAccessKey: "doppel-secret" } });
const Bucket = "invoices";
await s3.send(new PutObjectCommand({ Bucket, Key: "a.csv", Body: gzipSync("id\\n1\\n"), ContentEncoding: "gzip",
  Expires: new Date(Date.now() + 3600e3), Tagging: "team=billing", CacheControl: "private" }));
const Key = "b.csv";
const { UploadId } = await s3.send(new CreateMultipartUploadCommand({ Bucket, Key, ContentDisposition: "attachment" }));
const { ETag } = await s3.send(new UploadPartCommand({ Bucket, Key, UploadId, PartNumber: 1, Body: "id\\n2\\n" }));
await s3.send(new CompleteMultipartUploadCommand({ Bucket, Key, UploadId, MultipartUpload: { Parts: [{ PartNumber: 1, ETag }] } }));
await s3.send(new PutObjectCommand({ Bucket, Key: "c.csv", Body: "id\\n3\\n" }));
`
	writeTestFile(t, filepath.Join(e.app, "settings.mjs"), []byte(script))
	editConfig(t, e.app, b.config, func(c map[string]any) {
		c["scenarios"].(map[string]any)["settings"] = map[string]any{"command": []string{"node", "settings.mjs"}}
	})
	changedApp := filepath.Join(t.TempDir(), "changed")
	if err := copyApp(e.app, changedApp, depsFor(t)); err != nil {
		t.Fatal(err)
	}
	changed := filepath.Join(changedApp, "settings.mjs")
	replaceIn(t, changed, `CacheControl: "private"`, `CacheControl: "public"`)
	replaceIn(t, changed, `, ContentDisposition: "attachment"`, ``)
	replaceIn(t, changed, `Key: "c.csv"`, `Key: "c.csv", StorageClass: "STANDARD", ServerSideEncryption: "AES256"`)

	e.snapshot("base")
	names := map[string]string{}
	for _, name := range []string{"good", "same", "bad"} {
		names[name] = e.fork("base", name).Name
	}
	e.runScenario(names["good"], "settings")
	e.runScenario(names["same"], "settings")
	if out, code := e.doppel("run", names["bad"], "--scenario", "settings", "--code", changedApp); code != 0 {
		t.Fatalf("run changed: %d %s", code, out)
	}
	if d := e.diff(names["good"], names["same"]); !d.Equal {
		t.Fatalf("the same uploads on two forks: %+v", d)
	}
	d := e.diff(names["good"], names["bad"])
	if d.Equal || len(d.Files) != 2 || len(d.Calls) != 0 || d.Files[0].Path != "s3://invoices/a.csv" || d.Files[1].Path != "s3://invoices/b.csv" {
		t.Fatalf("want the two files whose settings changed: %+v", d)
	}
	if a, b := d.Files[0].A.Metadata, d.Files[0].B.Metadata; a["CacheControl"] != "private" || b["CacheControl"] != "public" ||
		b["ContentEncoding"] != "gzip" || b["Tagging team"] != "billing" || b["Expires"] == "" || a["Expires"] != b["Expires"] {
		t.Errorf("a.csv: %v %v", a, b)
	}
	if a, b := d.Files[1].A.Metadata, d.Files[1].B.Metadata; a["ContentDisposition"] != "attachment" || len(b) != 0 {
		t.Errorf("b.csv: %v %v", a, b)
	}
	for format, want := range map[string][]string{
		"text":     {"s3://invoices/a.csv", "metadata CacheControl=private", "metadata CacheControl=public", "metadata ContentDisposition=attachment"},
		"markdown": {"s3://invoices/a.csv", `"CacheControl": "private"`, `"CacheControl": "public"`, `"ContentDisposition": "attachment"`},
	} {
		out, stderr, code := runBin(t, "", e.extras, "diff", names["good"], names["bad"], "--config", filepath.Join(e.app, b.config), "--store", e.store, "--format", format)
		if code != 1 {
			t.Fatalf("%s: exit %d %s", format, code, stderr)
		}
		for _, w := range want {
			if !strings.Contains(string(out), w) {
				t.Errorf("%s report lacks %q:\n%s", format, w, out)
			}
		}
	}
}

const storeInvoiceCall = "      await storeInvoice(booking, now());"
const invoiceAmount = "amount_cents: Number(booking.amount_cents),"

func TestPlantedInvoiceBugs(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		good := e.fork("base", forkName(t, "good")).Name
		bad := e.fork("base", forkName(t, "bad")).Name
		skipped := e.fork("base", forkName(t, "skipped")).Name
		wrong := appCopy(t, "src/invoices.ts", invoiceAmount, "amount_cents: Number(booking.amount_cents) * 10,")
		skip := appCopy(t, "src/server.ts", storeInvoiceCall, "")
		e.run(good, "")
		e.run(bad, wrong)
		e.run(skipped, skip)
		nothingElse := func(d diffOut) bool {
			return len(d.Database)+len(d.Setup)+len(d.Calls)+len(d.Emails)+len(d.Responses)+len(d.Blocked) == 0
		}
		d := e.diff(good, bad)
		if d.Equal || len(d.Files) != 1 || !nothingElse(d) {
			t.Fatalf("want only the invoice: %+v", d)
		}
		f := d.Files[0]
		if !strings.HasPrefix(f.Path, "s3://invoices/") || !strings.HasSuffix(f.Path, ".json") || f.A == nil || f.B == nil || f.A.Change != "added" ||
			f.B.ContentType != "application/json" || f.B.Metadata["booking-id"] == "" || !strings.Contains(f.Text, `-  "amount_cents": `) || !strings.Contains(f.Text, `+  "amount_cents": `) {
			t.Fatalf("invoice diff: %+v", f)
		}
		d = e.diff(good, skipped)
		if d.Equal || len(d.Files) != 1 || d.Files[0].Path != f.Path || d.Files[0].B != nil || d.Files[0].A.Change != "added" || !nothingElse(d) {
			t.Fatalf("a skipped upload is the missing invoice only: %+v", d)
		}
		for _, code := range []string{wrong, skip} {
			if c := e.check(1, "--code", code); !c.Changed || len(c.Diff.Files) != 1 || c.Diff.Files[0].Path != f.Path {
				t.Fatalf("check: %+v", c.Diff)
			}
		}
		saved, code := e.doppel("diff", good, bad)
		if code != 1 {
			t.Fatalf("saved diff: %d %s", code, saved)
		}
		approval := expectFile(t, saved)
		if c := e.check(0, "--code", wrong, "--expect", approval); !c.Expectations.AsExpected || len(c.Expectations.Expected) != 1 || c.Expectations.Expected[0].Section != "files" {
			t.Fatalf("the saved invoice approves itself: %+v", c.Expectations)
		}
		if r := e.check(1, "--code", skip, "--expect", approval).Expectations; r.AsExpected || len(r.Unexpected) != 1 || len(r.Unmet) != 1 {
			t.Fatalf("another invoice change is not approved: %+v", r)
		}
	})
}

func TestInvoiceNoiseWithControl(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := sharedSnapshot(t, b)
		const render = invoiceAmount + "\n    render_ns: Math.round(performance.now() * 1e6),"
		noisy := appCopy(t, "src/invoices.ts", invoiceAmount, render)
		buggy := appCopy(t, "src/invoices.ts", invoiceAmount, render)
		replaceIn(t, filepath.Join(buggy, "src", "invoices.ts"), "amount_cents: Number(booking.amount_cents),", "amount_cents: Number(booking.amount_cents) * 10,")
		names := map[string]string{}
		for side, code := range map[string]string{"a": noisy, "c": noisy, "b": noisy, "d": buggy} {
			names[side] = e.fork("base", forkName(t, side)).Name
			e.run(names[side], code)
		}
		if d := e.diff(names["a"], names["b"]); d.Equal || len(d.Files) != 1 {
			t.Fatalf("without a control the render time differs: %+v", d)
		}
		same := e.diff(names["a"], names["b"], "--control", names["c"])
		if !same.Equal || len(same.Noise) != 1 || !strings.HasPrefix(same.Noise[0], "files: s3://invoices/") {
			t.Fatalf("the render time is noise: %+v", same)
		}
		bug := e.diff(names["a"], names["d"], "--control", names["c"])
		if bug.Equal || len(bug.Files) != 1 || !strings.Contains(bug.Files[0].Text, `+  "amount_cents": `) {
			t.Fatalf("the amount change must still show: %+v", bug)
		}
		if c := e.check(1, "--base", noisy, "--code", buggy, "--control"); !c.Changed || len(c.Diff.Files) != 1 || !strings.Contains(c.Diff.Files[0].Text, `+  "amount_cents": `) {
			t.Fatalf("check --control: %+v", c.Diff)
		}
	})
}

func TestInvoiceBugInEveryScenario(t *testing.T) {
	t.Parallel()
	forSQLite(t, func(t *testing.T, b backend) {
		e := newEnv(t, b)
		wrong := appCopy(t, "src/invoices.ts", invoiceAmount, "amount_cents: Number(booking.amount_cents) * 10,")
		c := e.check(1, "--code", wrong, "--scenario", "all")
		if len(c.Scenarios) != 2 {
			t.Fatalf("scenarios: %+v", c)
		}
		for _, s := range c.Scenarios {
			if !s.Changed || len(s.Diff.Files) != 1 || !strings.HasPrefix(s.Diff.Files[0].Path, "s3://invoices/") || len(s.Diff.Calls)+len(s.Diff.Database) != 0 {
				t.Fatalf("scenario %s: %+v", s.Name, s.Diff)
			}
		}
	})
}
