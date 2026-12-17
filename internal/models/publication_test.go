package models

import "testing"

type buildTag uint8

const (
	buildNone buildTag = iota
	buildV1Recorded
	buildV2Offline
)

type pubPC uint8

const (
	pubIdle pubPC = iota
	pubLocked
	pubJournaled
	pubMovedOld
	pubMovedNew
	pubDone
	pubCrashed
)

type pubState struct {
	current        buildTag
	retiredV1      bool
	journalV1      bool
	forkPinsV1     bool
	lockHolder     uint8
	pub            pubPC
	offlineChecked bool
	offlineBuilt   bool
}

const (
	lockNone      uint8 = 0
	lockPublisher uint8 = 1
	lockCollector uint8 = 2
	lockOffline   uint8 = 3
)

type pubConfig struct {
	bugNoJournal       bool
	bugCollectorNoLock bool
}

func runPublicationModel(cfg pubConfig) Result[pubState] {
	init := pubState{
		current:    buildV1Recorded,
		forkPinsV1: true,
	}
	return Explore(Spec[pubState]{
		Initial: []pubState{init},
		Next: func(s pubState) []Step[pubState] {
			var out Out[pubState]
			switch s.pub {
			case pubIdle:
				if s.lockHolder == lockNone {
					n := s
					n.lockHolder = lockPublisher
					n.pub = pubLocked
					out.Add("pub:lock", n)
				}
			case pubLocked:
				if cfg.bugNoJournal {
					n := s
					n.pub = pubJournaled
					out.Add("pub:skip_journal(BUG)", n)
				} else {
					n := s
					n.journalV1 = true
					n.pub = pubJournaled
					out.Add("pub:write_journal", n)
				}
				c := s
				c.lockHolder = lockNone
				c.pub = pubCrashed
				out.Add("pub:crash_after_lock", c)
			case pubJournaled:
				n := s
				if n.current == buildV1Recorded {
					n.current = buildNone
					n.retiredV1 = true
				}
				n.pub = pubMovedOld
				out.Add("pub:rename_current_to_retired", n)

				c := s
				c.lockHolder = lockNone
				c.pub = pubCrashed
				out.Add("pub:crash_after_journal", c)
			case pubMovedOld:
				n := s
				n.current = buildV2Offline
				n.pub = pubMovedNew
				out.Add("pub:rename_tmp_to_current", n)

				c := s
				c.lockHolder = lockNone
				c.pub = pubCrashed
				out.Add("pub:crash_between_renames", c)
			case pubMovedNew:
				n := s
				n.journalV1 = false
				n.lockHolder = lockNone
				n.pub = pubDone
				out.Add("pub:remove_journal_and_unlock", n)

				c := s
				c.lockHolder = lockNone
				c.pub = pubCrashed
				out.Add("pub:crash_after_second_rename", c)
			}

			if s.forkPinsV1 {
				n := s
				n.forkPinsV1 = false
				out.Add("fork:remove_old_fork", n)
			}

			if cfg.bugCollectorNoLock {
				if s.retiredV1 && !s.forkPinsV1 {
					n := s
					n.retiredV1 = false
					out.Add("collector:delete_retired_unlocked(BUG)", n)
				}
			} else if s.lockHolder == lockNone {
				if s.journalV1 || (s.retiredV1 && !s.forkPinsV1) {
					n := s
					if n.journalV1 {
						if n.current == buildNone && n.retiredV1 {
							n.current = buildV1Recorded
							n.retiredV1 = false
						}
						n.journalV1 = false
					}
					if n.retiredV1 && !n.forkPinsV1 {
						n.retiredV1 = false
					}
					out.Add("collector:lock_recover_and_collect", n)
				}
			}

			if !s.offlineChecked && s.lockHolder == lockNone {
				n := s
				n.offlineChecked = true
				if n.journalV1 {
					if n.current == buildNone && n.retiredV1 {
						n.current = buildV1Recorded
						n.retiredV1 = false
					}
					n.journalV1 = false
				}
				if n.current == buildNone {
					n.current = buildV2Offline
					n.offlineBuilt = true
				}
				out.Add("offline_check:load_and_maybe_rebuild", n)
			}

			return out
		},
		Invariants: []Invariant[pubState]{
			{
				Name: "ExistingForkBaselineIntact",
				Check: func(s pubState) bool {
					if !s.forkPinsV1 {
						return true
					}
					return s.current == buildV1Recorded || s.retiredV1
				},
			},
			{
				Name: "RollbackTargetSurvivesMidRename",
				Check: func(s pubState) bool {
					if s.current != buildNone {
						return true
					}
					return s.retiredV1
				},
			},
			{
				Name: "NoOfflineOverwriteOfRecordedSnapshot",
				Check: func(s pubState) bool {
					return !s.offlineBuilt
				},
			},
		},
	})
}

func TestPublicationModelReplaysPR50Bugs(t *testing.T) {
	replays(t, "PR #50 no-journal", runPublicationModel(pubConfig{bugNoJournal: true}), "invariant", "NoOfflineOverwriteOfRecordedSnapshot")
	replays(t, "PR #50 unlocked-collector", runPublicationModel(pubConfig{bugCollectorNoLock: true}), "invariant", "RollbackTargetSurvivesMidRename")
}

func TestPublicationModelFixedProtocolHolds(t *testing.T) {
	holds(t, "publication", runPublicationModel(pubConfig{}), 40)
}
