package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/envvars"
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
)

var doppelVariable = regexp.MustCompile(`^DOPPEL_[A-Za-z0-9_]+$`)

func (c *Config) checkVariables() error {
	check := func(field, value string, local map[string]string) error {
		var err error
		os.Expand(value, func(key string) string {
			if err != nil || !strings.HasPrefix(key, "DOPPEL_") {
				return ""
			}
			if !doppelVariable.MatchString(key) {
				err = fmt.Errorf("%s contains a malformed DOPPEL_* reference. Use ${NAME} without shell operators. See doppel help config", field)
				return ""
			}
			_, inherited := os.LookupEnv(key)
			_, global := c.Env[key]
			_, specific := local[key]
			if inherited || global || specific || (c.Runtime != nil && slices.Contains(c.Runtime.Env, key)) ||
				envvars.IsGenerated(nil, key) || envvars.IsAppHost(key) || fakes.Generated(c.Fakes, key) {
				return ""
			}
			db := envvars.SQLitePath
			if c.State.Type == "postgres" {
				db = envvars.DatabaseURL
			}
			err = fmt.Errorf("%s references unknown variable %q. For %s use ${%s}, for the server port use ${%s} and for HTTP requests use ${%s}. See doppel help config", field, key, c.State.Type, db, envvars.Port, envvars.AppURL)
			return ""
		})
		return err
	}
	checkLayer := func(field string, env map[string]string, commands ...Command) error {
		for name, value := range env {
			if err := check(field+"env."+name, value, nil); err != nil {
				return err
			}
		}
		for _, cmd := range commands {
			for _, arg := range cmd {
				if err := check(field+"command", arg, env); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := checkLayer("", c.Env); err != nil {
		return err
	}
	if err := checkLayer("app.", c.App.Env, c.App.Command); err != nil {
		return err
	}
	for name, cmds := range map[string][]Command{"snapshot.setup": c.Snapshot.Setup, "snapshot.seed": c.Snapshot.Seed, "run.setup": c.Run.Setup} {
		if err := checkLayer(name+" ", nil, cmds...); err != nil {
			return err
		}
	}
	for name, scenario := range c.Scenarios {
		if err := checkLayer("scenarios."+name+".", scenario.Env, scenario.Command); err != nil {
			return err
		}
	}
	return nil
}
