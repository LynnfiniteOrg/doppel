package mailmsg

import (
	"slices"
	"strings"
	"unicode/utf8"
)

var recipientFields = []string{"to", "cc", "bcc"}

func Envelope(email map[string]any, rcpts []string) {
	if len(rcpts) == 0 {
		return
	}
	sent := mailboxKeys(rcpts)
	named := map[string]bool{}
	var missed []any
	for _, field := range recipientFields {
		list, _ := email[field].([]any)
		for _, v := range list {
			key, address := headerMailbox(v)
			if address != "" && !sent[key] && !named[key] {
				missed = append(missed, address)
			}
			named[key] = true
		}
	}
	bcc, _ := email["bcc"].([]any)
	bcc = slices.Clone(bcc)
	for _, r := range rcpts {
		if !named[envelopeKey(r)] {
			bcc = append(bcc, r)
		}
	}
	setList(email, "bcc", bcc)
	setList(email, "not_sent_to", missed)
}

func NotIn(rcpts []string, list any) []any {
	sent := mailboxKeys(rcpts)
	var out []any
	values, _ := list.([]any)
	for _, v := range values {
		if key, _ := headerMailbox(v); !sent[key] {
			out = append(out, v)
		}
	}
	return out
}

func headerMailbox(v any) (key, address string) {
	s, _ := v.(string)
	a, err := addressParser.Parse(s)
	if err != nil {
		return "", ""
	}
	return mailboxKey(a.Address), strings.ToLower(a.Address)
}

func mailboxKeys(rcpts []string) map[string]bool {
	keys := map[string]bool{}
	for _, r := range rcpts {
		keys[envelopeKey(r)] = true
	}
	return keys
}

func setList(email map[string]any, field string, list []any) {
	if len(list) == 0 {
		delete(email, field)
		return
	}
	email[field] = list
}

func Recipients(email map[string]any) []string {
	missed := map[any]bool{}
	list, _ := email["not_sent_to"].([]any)
	for _, v := range list {
		missed[v] = true
	}
	var out []string
	for _, field := range recipientFields {
		list, _ := email[field].([]any)
		for _, v := range list {
			s, _ := v.(string)
			if b := Bare(s); b != "" && !missed[b] {
				out = append(out, b)
			}
		}
	}
	return out
}

func envelopeKey(r string) string {
	if a, err := addressParser.Parse(r); err == nil {
		return mailboxKey(a.Address)
	}
	return mailboxKey(r)
}

func mailboxKey(address string) string {
	address = strings.ToLower(address)
	at := strings.LastIndexByte(address, '@')
	labels := strings.Split(address[at+1:], ".")
	for i, label := range labels {
		if !isASCII(label) && utf8.ValidString(label) {
			labels[i] = "xn--" + punycode([]rune(label))
		}
	}
	return address[:at+1] + strings.Join(labels, ".")
}

func punycode(label []rune) string {
	const base, tmin, tmax, skew, damp = 36, 1, 26, 38, 700
	const digits = "abcdefghijklmnopqrstuvwxyz0123456789"
	var out strings.Builder
	for _, r := range label {
		if r < utf8.RuneSelf {
			out.WriteRune(r)
		}
	}
	basic := out.Len()
	if basic > 0 {
		out.WriteByte('-')
	}
	n, delta, bias := rune(utf8.RuneSelf), 0, 72
	for done := basic; done < len(label); {
		next := rune(utf8.MaxRune)
		for _, r := range label {
			if r >= n {
				next = min(next, r)
			}
		}
		delta += int(next-n) * (done + 1)
		n = next
		for _, r := range label {
			if r < n {
				delta++
			}
			if r != n {
				continue
			}
			q := delta
			for k := base; ; k += base {
				t := min(max(k-bias, tmin), tmax)
				if q < t {
					break
				}
				out.WriteByte(digits[t+(q-t)%(base-t)])
				q = (q - t) / (base - t)
			}
			out.WriteByte(digits[q])
			if done == basic {
				delta /= damp
			} else {
				delta /= 2
			}
			done++
			delta += delta / done
			k := 0
			for ; delta > (base-tmin)*tmax/2; k += base {
				delta /= base - tmin
			}
			bias = k + (base-tmin+1)*delta/(delta+skew)
			delta = 0
		}
		delta++
		n++
	}
	return out.String()
}
