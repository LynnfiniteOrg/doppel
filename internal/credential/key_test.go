package credential

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func keyLines(seed string, n int) []string {
	var out []string
	for i := range n {
		out = append(out, strings.Repeat(fmt.Sprintf("%sQ%02d", seed, i), 16)[:64])
	}
	return append(out, seed+"QtailQ==")
}

func pem(what string, lines []string) string {
	return "-----BEGIN " + what + "-----\n" + strings.Join(lines, "\n") + "\n-----END " + what + "-----\n"
}

const rsa = "RSA PRIVATE KEY"

func hidesKeys(t *testing.T, got string) {
	t.Helper()
	for _, seed := range []string{"madeA", "madeB"} {
		if strings.Contains(got, seed) || strings.Contains(got, "tailQ") {
			t.Errorf("part of a key is left:\n%s", got)
			return
		}
	}
}

func TestPrivateKeyText(t *testing.T) {
	a := keyLines("madeA", 6)
	key := pem(rsa, a)
	hidden := "-----BEGIN RSA PRIVATE KEY-----\n[secret 1]\n-----END RSA PRIVATE KEY-----\n"
	quoted, _ := json.Marshal(key)
	twice, _ := json.Marshal(string(quoted))
	for name, tc := range map[string]struct{ in, want string }{
		"alone":        {key, hidden},
		"in a log":     {"loaded\n" + key + "listening on 80\n", "loaded\n" + hidden + "listening on 80\n"},
		"crlf":         {strings.ReplaceAll(key, "\n", "\r\n"), strings.ReplaceAll(hidden, "\n", "\r\n")},
		"escaped":      {string(quoted), strings.ReplaceAll(`"`+hidden+`"`, "\n", `\n`)},
		"escaped 2x":   {string(twice), `"\"` + strings.ReplaceAll(hidden, "\n", `\\n`) + `\""`},
		"no end":       {"x\n-----BEGIN RSA PRIVATE KEY-----\n" + strings.Join(a[:4], "\n") + "\nstopped here\n", "x\n-----BEGIN RSA PRIVATE KEY-----\n[secret 1]\nstopped here\n"},
		"cut in line":  {strings.TrimSuffix(string(quoted[:200]), "\\") + "...", `"-----BEGIN RSA PRIVATE KEY-----\n[secret 1]...`},
		"no beginning": {strings.Join(a[2:], "\n") + "\n-----END RSA PRIVATE KEY-----\nstopped\n", "[secret 1]\n-----END RSA PRIVATE KEY-----\nstopped\n"},
		"legacy":       {strings.Replace(key, "KEY-----\n", "KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0011\n\n", 1), hidden},
	} {
		got := printed(tc.in)
		hidesKeys(t, got)
		if got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
	for _, s := range []string{pem("CERTIFICATE", a), pem("PUBLIC KEY", a), "ssh-rsa " + a[0], strings.Join(a, "\n")} {
		if got := printed(s); got != s {
			t.Errorf("public text was hidden:\n%s", got)
		}
	}
	for _, s := range []string{pem("CERTIFICATE", a), pem("PUBLIC KEY", a)} {
		if got := printed(map[string]any{"private_key": s}); strings.Contains(got, "[secret") {
			t.Errorf("public text was hidden:\n%s", got)
		}
	}
}

func diffOf(lines ...string) string {
	return "--- a/x\n+++ b/x\n@@ -1,9 +1,9 @@\n" + strings.Join(lines, "\n") + "\n"
}

func TestPrivateKeyInDiff(t *testing.T) {
	a, b := keyLines("madeA", 9), keyLines("madeB", 9)
	begin, end := "-----BEGIN "+rsa+"-----", "-----END "+rsa+"-----"
	each := func(prefix string, lines ...string) []string {
		var out []string
		for _, l := range lines {
			out = append(out, prefix+l)
		}
		return out
	}
	join := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}
		return out
	}
	for name, tc := range map[string]struct{ in, want string }{
		"another key": {diffOf(join([]string{" " + begin}, each("-", a...), each("+", b...), []string{" " + end})...),
			diffOf(" "+begin, "-[secret 1]", "+[secret 2]", " "+end)},
		"added": {diffOf(join([]string{" x", "+" + begin}, each("+", a...), []string{"+" + end})...), diffOf(" x", "+"+begin, "+[secret 1]", "+"+end)},
		"only the middle": {diffOf(join(each(" ", a[2:5]...), []string{"-" + a[5], "+" + b[5]}, each(" ", a[6:9]...))...),
			diffOf(" [secret 1]", "-[secret 2]", "+[secret 3]", " [secret 4]")},
		"end out of sight": {diffOf(join([]string{"-" + a[6], "+" + b[6]}, each(" ", a[7:]...))...), diffOf("-[secret 1]", "+[secret 2]", " [secret 3]")},
		"near the end": {diffOf(join(each(" ", a[5:8]...), []string{"-" + a[8], "+" + b[8], " " + a[9], " " + end, " done"})...),
			diffOf(" [secret 1]", "-[secret 2]", "+[secret 3]", " [secret 4]", " "+end, " done")},
		"short key": {diffOf(" "+begin, "-madeAQtailQ", "+madeBQtailQ", " "+end), diffOf(" "+begin, "-[secret 1]", "+[secret 2]", " "+end)},
		"other end": {diffOf(" "+begin, "-"+a[0], "------END "+rsa+"-----", "+"+b[0], "+"+end, " port=80"),
			diffOf(" "+begin, "-[secret 1]", "------END "+rsa+"-----", "+[secret 2]", "+"+end, " port=80")},
		"indented": {diffOf(" key: |", "   "+begin, "-  "+a[0], "+  "+b[0], "   "+end), diffOf(" key: |", "   "+begin, "-  [secret 1]", "+  [secret 2]", "   "+end)},
		"json line": {diffOf(`-  "k": "`+strings.ReplaceAll(pem(rsa, a), "\n", `\n`)+`",`, `+  "k": 1,`),
			diffOf(`-  "k": "`+begin+`\n[secret 1]\n`+end+`\n",`, `+  "k": 1,`)},
	} {
		got := printed(tc.in)
		hidesKeys(t, got)
		if got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, tc.want)
		}
	}
	hashes := []string{strings.Repeat("0a1b", 16), strings.Repeat("2c3d", 16)}
	for _, s := range []string{
		diffOf(join([]string{" -----BEGIN CERTIFICATE-----"}, each("-", a...), each("+", b...), []string{" -----END CERTIFICATE-----"})...),
		diffOf(join(each(" ", a[7:]...), []string{" -----END CERTIFICATE-----", "-x", "+y"})...),
		diffOf(" "+hashes[0], "-"+hashes[1], "+"+hashes[0]),
		diffOf(" one", "-two", "+three"),
	} {
		if got := printed(s); got != s {
			t.Errorf("public text was hidden:\n%s", got)
		}
	}
	got := printed([]any{pem(rsa, a), diffOf(join([]string{"-" + begin}, each("-", a...), []string{"-" + end, "+none"})...)})
	hidesKeys(t, got)
	if strings.Count(got, "[secret 1]") != 2 || strings.Contains(got, "secret 2") {
		t.Error(got)
	}
}

func TestPrivateKeyField(t *testing.T) {
	a, b := pem(rsa, keyLines("madeA", 3)), pem(rsa, keyLines("madeB", 3))
	got := printed(decode(t, fmt.Sprintf(`{"path":"after.private_key","a":%q,"b":%q,"text":%q}`, a, b, diffOf("-first line of an odd key", "+another first line", " kept"))))
	hidesKeys(t, got)
	if strings.Contains(got, "odd") || strings.Contains(got, "kept") || !strings.Contains(got, "secret 5") {
		t.Error(got)
	}
	file := `{"a":{"change":"modified","sha256":"5f9d"},"path":"app/reset_password","text":"--- a/x\n+++ b/x\n@@ -1 +1 @@\n-old words\n+new words\n"}`
	if got := printed(decode(t, file)); got != file {
		t.Errorf("a file's path hid its text: %s", got)
	}
}
