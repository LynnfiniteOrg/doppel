package models

import "testing"

type rmPC uint8

const (
	rmIdle rmPC = iota
	rmLoaded
	rmLocked
	rmMovedToTrash
	rmUnlockedToDelete
	rmDone
)

type runForkPC uint8

const (
	rfIdle runForkPC = iota
	rfLoaded
	rfLocked
	rfDone
)

type forkLifecycleState struct {
	diskGen        uint8
	nextGen        uint8
	lockExcl       uint8
	lockShared     uint8
	rm1            rmPC
	rm1TargetGen   uint8
	rm2            rmPC
	rm2TargetGen   uint8
	runner         runForkPC
	diffReading    uint8
	deletedNewer   bool
	diffCorrupt    bool
	recreatedEmpty bool
}

type forkLifecycleConfig struct {
	bugUnlockBeforeDelete bool
	bugSkipRMReload       bool
	bugRunSkipsReload     bool
	disableDiff           bool
	disableRun            bool
}

func runForkLifecycleModel(cfg forkLifecycleConfig) Result[forkLifecycleState] {
	init := forkLifecycleState{
		diskGen: 1,
		nextGen: 2,
	}
	stepRM := func(s forkLifecycleState, id uint8, pc rmPC, targetGen uint8, set func(*forkLifecycleState, rmPC, uint8)) []Step[forkLifecycleState] {
		var out Out[forkLifecycleState]
		tag := "rm1"
		if id == 2 {
			tag = "rm2"
		}
		switch pc {
		case rmIdle:
			if s.diskGen != 0 {
				n := s
				set(&n, rmLoaded, s.diskGen)
				out.Add(tag+":load_fork", n)
			}
		case rmLoaded:
			if s.lockExcl == 0 && s.lockShared == 0 {
				n := s
				n.lockExcl = id
				if n.diskGen == 0 {
					n.lockExcl = 0
					set(&n, rmDone, 0)
					out.Add(tag+":lock_and_not_found", n)
				} else if cfg.bugSkipRMReload {
					set(&n, rmLocked, targetGen)
					out.Add(tag+":lock_without_reload(BUG)", n)
				} else {
					set(&n, rmLocked, n.diskGen)
					out.Add(tag+":lock_and_reload", n)
				}
			}
		case rmLocked:
			if cfg.bugUnlockBeforeDelete {
				n := s
				n.lockExcl = 0
				set(&n, rmUnlockedToDelete, targetGen)
				out.Add(tag+":unlock_before_delete(BUG)", n)
			} else {
				n := s
				if n.diskGen > targetGen {
					n.deletedNewer = true
				}
				n.diskGen = 0
				n.lockExcl = 0
				set(&n, rmMovedToTrash, targetGen)
				out.Add(tag+":rename_to_trash_and_unlock", n)
			}
		case rmUnlockedToDelete:
			n := s
			if n.diskGen > targetGen {
				n.deletedNewer = true
			}
			if n.diffReading != 0 && n.diskGen == n.diffReading {
				n.diffCorrupt = true
			}
			n.diskGen = 0
			set(&n, rmDone, targetGen)
			out.Add(tag+":remove_all_fork_dir(BUG)", n)
		case rmMovedToTrash:
			n := s
			set(&n, rmDone, targetGen)
			out.Add(tag+":remove_all_private_trash", n)
		}
		return out
	}

	return Explore(Spec[forkLifecycleState]{
		Initial: []forkLifecycleState{init},
		Next: func(s forkLifecycleState) []Step[forkLifecycleState] {
			var out Out[forkLifecycleState]
			out = append(out, stepRM(s, 1, s.rm1, s.rm1TargetGen, func(st *forkLifecycleState, pc rmPC, tg uint8) {
				st.rm1, st.rm1TargetGen = pc, tg
			})...)
			out = append(out, stepRM(s, 2, s.rm2, s.rm2TargetGen, func(st *forkLifecycleState, pc rmPC, tg uint8) {
				st.rm2, st.rm2TargetGen = pc, tg
			})...)

			if !cfg.disableRun {
				switch s.runner {
				case rfIdle:
					if s.diskGen != 0 {
						n := s
						n.runner = rfLoaded
						out.Add("run:load_fork", n)
					}
				case rfLoaded:
					if s.lockExcl == 0 && s.lockShared == 0 {
						n := s
						n.lockExcl = 3
						if !cfg.bugRunSkipsReload && n.diskGen == 0 {
							n.lockExcl = 0
							n.runner = rfDone
							out.Add("run:lock_reload_not_found", n)
						} else {
							n.runner = rfLocked
							out.Add("run:lock_exclusive", n)
						}
					}
				case rfLocked:
					n := s
					if n.diskGen == 0 {
						n.recreatedEmpty = true
					}
					n.lockExcl = 0
					n.runner = rfDone
					out.Add("run:mkdir_runs_and_finish", n)
				}
			}

			if s.diskGen == 0 && s.nextGen <= 3 && s.lockExcl == 0 && s.lockShared == 0 {
				n := s
				n.diskGen = n.nextGen
				n.nextGen++
				out.Add("fork:create_under_same_name", n)
			}

			if !cfg.disableDiff {
				if s.diffReading == 0 && s.diskGen != 0 && s.lockExcl == 0 {
					n := s
					n.lockShared++
					n.diffReading = n.diskGen
					out.Add("diff:lock_shared_and_read", n)
				} else if s.diffReading != 0 {
					n := s
					n.lockShared--
					n.diffReading = 0
					out.Add("diff:release", n)
				}
			}
			return out
		},
		Invariants: []Invariant[forkLifecycleState]{
			{
				Name:  "RmNeverDeletesNewerFork",
				Check: func(s forkLifecycleState) bool { return !s.deletedNewer },
			},
			{
				Name: "DiffNeverReadsDeletedFork",
				Check: func(s forkLifecycleState) bool {
					return !s.diffCorrupt && (s.diffReading == 0 || s.diskGen == s.diffReading)
				},
			},
			{
				Name:  "RunNeverRecreatesDeletedFork",
				Check: func(s forkLifecycleState) bool { return !s.recreatedEmpty },
			},
		},
	})
}

func TestForkLifecycleModelReplaysPR80AndRunRaceBugs(t *testing.T) {
	replays(t, "PR #80 diff-race", runForkLifecycleModel(forkLifecycleConfig{bugUnlockBeforeDelete: true}), "invariant", "DiffNeverReadsDeletedFork")
	replays(t, "PR #80 name-reuse", runForkLifecycleModel(forkLifecycleConfig{bugUnlockBeforeDelete: true, disableDiff: true, disableRun: true}), "invariant", "RmNeverDeletesNewerFork")
	replays(t, "missing rm reload", runForkLifecycleModel(forkLifecycleConfig{bugSkipRMReload: true, disableDiff: true, disableRun: true}), "invariant", "RmNeverDeletesNewerFork")
	replays(t, "run racing rm", runForkLifecycleModel(forkLifecycleConfig{bugRunSkipsReload: true, disableDiff: true}), "invariant", "RunNeverRecreatesDeletedFork")
}

func TestForkLifecycleModelFixedProtocolHolds(t *testing.T) {
	holds(t, "fork lifecycle", runForkLifecycleModel(forkLifecycleConfig{}), 50)
}
