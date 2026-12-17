package mail

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

type store struct {
	mu    sync.Mutex
	file  string
	data  data
	clock func() time.Time
}

type data struct {
	Counter int                       `json:"counter"`
	Emails  map[string]map[string]any `json:"emails"`
}

func loadStore(file string, clock func() time.Time) (*store, error) {
	s := &store{file: file, data: data{Emails: map[string]map[string]any{}}, clock: clock}
	if b, err := os.ReadFile(file); err == nil {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		if err := dec.Decode(&s.data); err != nil {
			return nil, fmt.Errorf("mail fake state: %w", err)
		}
		if s.data.Emails == nil {
			s.data.Emails = map[string]map[string]any{}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

func (s *store) add(email, extra map[string]any) (string, int) {
	s.data.Counter++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", s.data.Counter)
	stored := map[string]any{"object": "email", "id": id, "created_at": s.clock().UTC().Format(time.RFC3339), "last_event": "delivered"}
	for _, m := range []map[string]any{email, extra} {
		for k, v := range m {
			stored[k] = v
		}
	}
	s.data.Emails[id] = stored
	return id, s.data.Counter
}

func (s *store) save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.file, b, 0o644)
}
