package models

import (
	"fmt"
	"testing"
)

type runWorkerPC uint8

const (
	rwInit runWorkerPC = iota
	rwJoined
	rwHasSlot
	rwHasFork
	rwHasSetup
	rwRunningApp
	rwDone
)

type concurrencyState struct {
	w          [2]runWorkerPC
	joined     [2]bool
	hasSlot    [2]bool
	hasFork    [2]bool
	expected   int8
	settingUp  bool
	apps       int8
	slotHolder uint8
	forkHolder [2]bool
	setupCount int8
}

type concurrencyModelCfg struct {
	bugJoinBeforeSlot bool
}

func runConcurrencyLimitModel(cfg concurrencyModelCfg) Result[concurrencyState] {
	init := concurrencyState{}
	return Explore(Spec[concurrencyState]{
		Initial:   []concurrencyState{init},
		MaxStates: 50000,
		Next: func(s concurrencyState) []Step[concurrencyState] {
			var out Out[concurrencyState]
			for i := range 2 {
				id := uint8(i + 1)
				label := fmt.Sprintf("w%d", i)
				pc := s.w[i]
				if cfg.bugJoinBeforeSlot {
					switch pc {
					case rwInit:
						n := s
						n.joined[i] = true
						n.expected++
						n.w[i] = rwJoined
						out.Add(label+":join_checkout", n)
					case rwJoined:
						if s.slotHolder == 0 {
							n := s
							n.slotHolder = id
							n.hasSlot[i] = true
							n.w[i] = rwHasSlot
							out.Add(label+":acquire_run_slot", n)
						}
					case rwHasSlot:
						if !s.forkHolder[i] {
							n := s
							n.forkHolder[i] = true
							n.hasFork[i] = true
							n.w[i] = rwHasFork
							out.Add(label+":lock_fork", n)
						}
					case rwHasFork:
						if !s.settingUp && s.apps == 0 {
							n := s
							n.settingUp = true
							n.setupCount++
							n.w[i] = rwHasSetup
							out.Add(label+":setup", n)
						}
					case rwHasSetup:
						afterSetup := s
						afterSetup.settingUp = false
						if afterSetup.joined[i] {
							afterSetup.joined[i] = false
							afterSetup.expected--
						}
						if afterSetup.expected == 0 {
							afterSetup.apps++
							afterSetup.w[i] = rwRunningApp
							out.Add(label+":leave_and_app", afterSetup)
						}
					case rwRunningApp:
						done := s
						done.apps--
						done.forkHolder[i] = false
						done.hasFork[i] = false
						done.slotHolder = 0
						done.hasSlot[i] = false
						done.w[i] = rwDone
						out.Add(label+":finish_release", done)
					}
					continue
				}

				switch pc {
				case rwInit:
					if s.slotHolder == 0 {
						n := s
						n.slotHolder = id
						n.hasSlot[i] = true
						n.w[i] = rwHasSlot
						out.Add(label+":acquire_run_slot", n)
					}
				case rwHasSlot:
					if !s.forkHolder[i] {
						n := s
						n.forkHolder[i] = true
						n.hasFork[i] = true
						n.w[i] = rwHasFork
						out.Add(label+":lock_fork", n)
					}
				case rwHasFork:
					n := s
					n.joined[i] = true
					n.expected++
					n.w[i] = rwJoined
					out.Add(label+":join_checkout", n)
				case rwJoined:
					if !s.settingUp && s.apps == 0 {
						n := s
						n.settingUp = true
						n.setupCount++
						n.w[i] = rwHasSetup
						out.Add(label+":setup", n)
					}
				case rwHasSetup:
					n := s
					n.settingUp = false
					if n.joined[i] {
						n.joined[i] = false
						n.expected--
					}
					if n.expected == 0 {
						n.apps++
						n.w[i] = rwRunningApp
						out.Add(label+":leave_and_app", n)
					}
				case rwRunningApp:
					n := s
					n.apps--
					n.forkHolder[i] = false
					n.hasFork[i] = false
					n.slotHolder = 0
					n.hasSlot[i] = false
					n.w[i] = rwDone
					out.Add(label+":finish_release", n)
				}
			}
			return out
		},
		Invariants: []Invariant[concurrencyState]{
			{
				Name: "at_most_cap_slots_active",
				Check: func(s concurrencyState) bool {
					active := 0
					if s.hasSlot[0] {
						active++
					}
					if s.hasSlot[1] {
						active++
					}
					return active <= 1
				},
			},
			{
				Name:  "setup_never_overlaps_apps",
				Check: func(s concurrencyState) bool { return !(s.settingUp && s.apps > 0) },
			},
			{
				Name: "no_more_than_one_setup",
				Check: func(s concurrencyState) bool {
					inSetup := 0
					if s.w[0] == rwHasSetup {
						inSetup++
					}
					if s.w[1] == rwHasSetup {
						inSetup++
					}
					return inSetup <= 1
				},
			},
		},
		AllowTerminal: func(s concurrencyState) bool {
			return s.w[0] == rwDone && s.w[1] == rwDone && s.slotHolder == 0 && s.expected == 0 && !s.settingUp && s.apps == 0
		},
	})
}

func TestConcurrencyLimitReplaysJoinBeforeSlotDeadlockBug(t *testing.T) {
	replays(t, "join before slot deadlock", runConcurrencyLimitModel(concurrencyModelCfg{bugJoinBeforeSlot: true}), "deadlock", deadlock)
}

func TestConcurrencyLimitFixedProtocolHolds(t *testing.T) {
	holds(t, "concurrency limit", runConcurrencyLimitModel(concurrencyModelCfg{}), 12)
}
