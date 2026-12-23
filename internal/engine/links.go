package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/clone"
	"github.com/LynnfiniteOrg/doppel/internal/config"
)

const tablespaceDir = "state/pg_tblspc/"

// settleSnapshot checks the folder a snapshot is being built in. It runs after
// the setup, before the app starts, and again after the seed.
func settleSnapshot(dir string, st config.State, when string) error {
	links, files, err := clone.FindLinksAndFiles(dir)
	if err != nil {
		return err
	}
	if err := settleLinks(dir, links, st, when); err != nil {
		return err
	}
	if st.Type == "postgres" {
		// The server is running, and nobody hard-links into its folder.
		files = slices.DeleteFunc(files, func(file string) bool { return strings.HasPrefix(filepath.ToSlash(file), "state/") })
	}
	if err := clone.SeparateHardLinks(dir, files); err != nil {
		return fmt.Errorf("give the snapshot its own copy of a hard-linked file: %w", err)
	}
	return nil
}

func settleLinks(dir string, links []string, st config.State, when string) error {
	if len(links) == 0 {
		return nil
	}
	const remedy = "Copy the data in snapshot.setup instead of linking to it, then take the snapshot again."
	if st.Type == "postgres" {
		for _, link := range links {
			if slash := filepath.ToSlash(link); strings.HasPrefix(slash, tablespaceDir) {
				return errorf(ErrOutsideLink, "after the %s, the database has a tablespace: %s. Every fork would share the tables in it. Leave out CREATE TABLESPACE in snapshot.setup and snapshot.seed, so that the tables stay in the database's own folder, then take the snapshot again.", when, describeLink(dir, link))
			}
		}
	}
	if err := clone.SettleLinks(dir, links); err != nil {
		return linkProblem(err, fmt.Sprintf("after the %s, doppel's data folder has a link that forks can't have a copy of", when), remedy)
	}
	if err := checkDatabaseLinks(dir, st); err != nil {
		return linkProblem(err, fmt.Sprintf("after the %s", when), remedy)
	}
	return nil
}

func describeLink(dir, link string) string {
	_, err := clone.NewLinks(dir).Text(link)
	if e, ok := errors.AsType[*clone.LinkError](err); ok {
		return e.Describe()
	}
	return filepath.ToSlash(link) + " is a link"
}

// checkForkLinks looks at the links of a fork that is about to run.
func checkForkLinks(dir string, links []string, st config.State, what, remedy string) error {
	links = appLinks(links)
	if len(links) == 0 {
		return nil
	}
	if out, err := outsideLinks(dir, links); err != nil {
		return err
	} else if len(out) > 0 {
		return linkProblem(out[0], what, remedy)
	}
	return linkProblem(checkDatabaseLinks(dir, st), what, remedy)
}

func outsideLinks(dir string, links []string) ([]*clone.LinkError, error) {
	var out []*clone.LinkError
	l := clone.NewLinks(dir)
	for _, link := range appLinks(links) {
		_, err := l.Text(link)
		if e, ok := errors.AsType[*clone.LinkError](err); ok {
			if !e.Inside {
				out = append(out, e)
			}
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	return out, nil
}

// appLinks leaves out runs/, which holds doppel's own logs and the temporary
// files of a run, and is never copied for another run.
func appLinks(links []string) []string {
	var kept []string
	for _, link := range links {
		if !strings.HasPrefix(filepath.ToSlash(link), "runs/") {
			kept = append(kept, link)
		}
	}
	return kept
}

// checkDatabaseLinks refuses a SQLite database that is a link to another part
// of the folder. Doppel reads databases from the state folder alone, so it
// would find no rows there and see no changes.
func checkDatabaseLinks(dir string, st config.State) error {
	if st.Type != "sqlite" {
		return nil
	}
	l := clone.NewLinks(dir)
	for _, name := range st.Databases {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			rel := filepath.Join("state", name+suffix)
			final, err := l.Resolve(rel)
			if err != nil {
				return err
			}
			if final = filepath.ToSlash(final); !strings.HasPrefix(final, "state/") {
				return errorf(ErrOutsideLink, "the database file %s leads to %s, but databases have to stay in DOPPEL_STATE_DIR", filepath.ToSlash(rel), final)
			}
		}
	}
	return nil
}

// checkStateLinks keeps doppel from reading a database through a link that
// leads out of the snapshot or fork, whose state folder is dir.
func checkStateLinks(dir string) error {
	links, err := clone.FindLinks(dir)
	if err != nil || len(links) == 0 {
		return err
	}
	for i := range links {
		links[i] = filepath.Join(filepath.Base(dir), links[i])
	}
	out, err := outsideLinks(filepath.Dir(dir), links)
	if err != nil || len(out) == 0 {
		return err
	}
	return linkProblem(out[0], "the database can't be read without leaving doppel's data folder", "Check what made that link. Doppel left it as it is.")
}

func snapshotLinkProblem(name string, err error) error {
	return linkProblem(err, fmt.Sprintf("snapshot %q has a link that forks can't have a copy of", name),
		fmt.Sprintf("Change snapshot.setup to copy the data instead of linking to it, then take a new snapshot with: doppel snapshot %s --replace", name))
}

// linkProblem explains a link error, and returns any other error unchanged.
func linkProblem(err error, what, remedy string) error {
	if e, ok := errors.AsType[*clone.LinkError](err); ok {
		if e.Inside {
			return errorf(ErrOutsideLink, "%s: %v. %s", what, e, remedy)
		}
		return errorf(ErrOutsideLink, "%s: %s. Every fork would write to that place instead of its own copy. %s", what, e.Describe(), remedy)
	}
	if e, ok := errors.AsType[*Error](err); ok && e.Code == ErrOutsideLink {
		return errorf(ErrOutsideLink, "%s: %s. %s", what, e.Message, remedy)
	}
	return err
}

func outsideLinkWarnings(run int, out []string) []string {
	var warnings []string
	for _, link := range out {
		warnings = append(warnings, fmt.Sprintf("run %d left a link that leads out of its fork: %s. Anything written there went to that place, not to the fork, and isn't compared. Doppel left the link as it is.", run, link))
	}
	return warnings
}
