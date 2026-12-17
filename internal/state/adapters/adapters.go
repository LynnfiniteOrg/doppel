package adapters

import (
	"fmt"

	"github.com/LynnfiniteOrg/doppel/internal/config"
	"github.com/LynnfiniteOrg/doppel/internal/state"
	"github.com/LynnfiniteOrg/doppel/internal/state/postgres"
	"github.com/LynnfiniteOrg/doppel/internal/state/sqlite"
)

func New(c config.State, env []string) (state.State, error) {
	switch c.Type {
	case "sqlite":
		return sqlite.State{Databases: c.Databases}, nil
	case "postgres":
		return postgres.State{Database: c.Database, Env: env}, nil
	}
	return nil, fmt.Errorf("unknown state type %q", c.Type)
}
