package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/LynnfiniteOrg/doppel/internal/diff"
	"github.com/LynnfiniteOrg/doppel/internal/engine"
)

type expectFlag struct {
	path string
	set  bool
}

func (f *expectFlag) String() string { return f.path }

func (f *expectFlag) Set(v string) error {
	if f.set {
		return fmt.Errorf("given more than once; put every expectation in one file")
	}
	if v == "" {
		return fmt.Errorf("needs a file")
	}
	f.path, f.set = v, true
	return nil
}

func loadExpect(path string) (*diff.Expectations, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		code := engine.ErrExpectInvalid
		if errors.Is(err, os.ErrNotExist) {
			code = engine.ErrExpectNotFound
		}
		return nil, &engine.Error{Code: code, Message: err.Error()}
	}
	e, err := diff.ParseExpectations(b)
	if err != nil {
		return nil, &engine.Error{Code: engine.ErrExpectInvalid, Message: fmt.Sprintf("%s: %s", path, err)}
	}
	return e, nil
}
