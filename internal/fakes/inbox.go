package fakes

import (
	"github.com/LynnfiniteOrg/doppel/internal/inbox"
	"github.com/LynnfiniteOrg/doppel/internal/record"
)

func NewInbox(rec *record.Recorder) *inbox.Inbox {
	in := inbox.New(Entries)
	in.Attach(rec)
	return in
}
