package mailmsg

import (
	"reflect"
	"testing"
)

func TestEnvelope(t *testing.T) {
	for name, c := range map[string]struct {
		headers       string
		rcpts         []string
		to, cc, bcc   []any
		missed        []any
		wantDelivered []string
	}{
		"agree":              {"To: Ann <ann@x.com>\r\nCc: bob@x.com\r\n", []string{"ann@x.com", "bob@x.com"}, []any{"Ann <ann@x.com>"}, []any{"bob@x.com"}, nil, nil, []string{"ann@x.com", "bob@x.com"}},
		"envelope only":      {"To: ann@x.com\r\n", []string{"ann@x.com", "audit@x.com"}, []any{"ann@x.com"}, nil, []any{"audit@x.com"}, nil, []string{"ann@x.com", "audit@x.com"}},
		"left out of to":     {"To: ann@x.com, Bob <Bob@x.com>\r\n", []string{"ann@x.com"}, []any{"ann@x.com", "Bob <Bob@x.com>"}, nil, nil, []any{"bob@x.com"}, []string{"ann@x.com"}},
		"left out of cc":     {"To: ann@x.com\r\nCc: bob@x.com\r\n", []string{"ann@x.com"}, []any{"ann@x.com"}, []any{"bob@x.com"}, nil, []any{"bob@x.com"}, []string{"ann@x.com"}},
		"bcc header sent":    {"To: ann@x.com\r\nBcc: Eve <eve@x.com>\r\n", []string{"ann@x.com", "eve@x.com"}, []any{"ann@x.com"}, nil, []any{"Eve <eve@x.com>"}, nil, []string{"ann@x.com", "eve@x.com"}},
		"bcc header and not": {"To: ann@x.com\r\nBcc: eve@x.com\r\n", []string{"ann@x.com", "audit@x.com"}, []any{"ann@x.com"}, nil, []any{"eve@x.com", "audit@x.com"}, []any{"eve@x.com"}, []string{"ann@x.com", "audit@x.com"}},
		"case":               {"To: Ann@X.com\r\n", []string{"ANN@x.COM"}, []any{"Ann@X.com"}, nil, nil, nil, []string{"ann@x.com"}},
		"named twice":        {"To: ann@x.com, bob@x.com\r\nCc: BOB@x.com, ann@x.com\r\n", []string{"ann@x.com"}, []any{"ann@x.com", "bob@x.com"}, []any{"BOB@x.com", "ann@x.com"}, nil, []any{"bob@x.com"}, []string{"ann@x.com", "ann@x.com"}},
		"two to headers":     {"To: ann@x.com\r\nTo: bob@x.com\r\n", []string{"bob@x.com"}, []any{"ann@x.com", "bob@x.com"}, nil, nil, []any{"ann@x.com"}, []string{"bob@x.com"}},
		"group":              {"To: Team: ann@x.com, Bob <bob@x.com>;\r\n", []string{"bob@x.com"}, []any{"ann@x.com", "Bob <bob@x.com>"}, nil, nil, []any{"ann@x.com"}, []string{"bob@x.com"}},
		"empty group":        {"To: undisclosed-recipients:;\r\n", []string{"ann@x.com"}, []any{"undisclosed-recipients:;"}, nil, []any{"ann@x.com"}, nil, []string{"ann@x.com"}},
		"unreadable header":  {"To: Smith, Ann <ann@x.com>\r\n", []string{"ann@x.com"}, []any{"Smith, Ann <ann@x.com>"}, nil, []any{"ann@x.com"}, nil, []string{"ann@x.com"}},
		"no to header":       {"", []string{"ann@x.com"}, nil, nil, []any{"ann@x.com"}, nil, []string{"ann@x.com"}},
		"no envelope":        {"To: ann@x.com\r\nBcc: eve@x.com\r\n", nil, []any{"ann@x.com"}, nil, []any{"eve@x.com"}, nil, []string{"ann@x.com", "eve@x.com"}},
		"international name": {"To: ann@Bücher.example, bob@例え.テスト\r\n", []string{"ann@xn--bcher-kva.example", "bob@xn--r8jz45g.xn--zckzah"}, []any{"ann@Bücher.example", "bob@例え.テスト"}, nil, nil, nil, []string{"ann@bücher.example", "bob@例え.テスト"}},
	} {
		t.Run(name, func(t *testing.T) {
			email, _ := Parse([]byte("From: shop@x.com\r\n"+c.headers+"Subject: Hi\r\n\r\nx"), c.rcpts)
			want := map[string]any{"from": "shop@x.com", "subject": "Hi", "text": "x"}
			for field, list := range map[string][]any{"to": c.to, "cc": c.cc, "bcc": c.bcc, "not_sent_to": c.missed} {
				if list != nil {
					want[field] = list
				}
			}
			for range 2 {
				if !reflect.DeepEqual(email, want) {
					t.Fatalf("got %v, want %v", email, want)
				}
				if got := Recipients(email); !reflect.DeepEqual(got, c.wantDelivered) {
					t.Fatalf("recipients %v, want %v", got, c.wantDelivered)
				}
				Envelope(email, c.rcpts)
			}
		})
	}
}

func TestPunycode(t *testing.T) {
	for in, want := range map[string]string{
		"bücher":    "bcher-kva",
		"münchen":   "mnchen-3ya",
		"他们为什么不说中文": "ihqwcrb4cv8a8dqg056pqjye",
		"почемужеонинеговорятпорусски": "b1abfaaepdrnnbgefbadotcwatmq2g4l",
		"3年b組金八先生": "3b-ww4c5e180e575a65lsy2b",
		"😀":        "e28h",
	} {
		if got := punycode([]rune(in)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
