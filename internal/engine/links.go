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
	"github.com/LynnfiniteOrg/doppel/internal/fakes"
)

const tablespaceDir = "state/pg_tblspc/"

func settleSnapshot(dir string, st config.State, when string) error {
	found := clone.Look(dir)
	if err := unlistedProblem(found.Unlisted, "after the "+when, "Change snapshot.setup so that doppel can list that folder, then take the snapshot again."); err != nil {
		return err
	}
	if err := settleLinks(dir, found.Links, st, when); err != nil {
		return err
	}
	if err := separateHardLinks(dir, found.Files, st); err != nil {
		return fmt.Errorf("give the snapshot its own copy of a hard-linked file: %w", err)
	}
	return nil
}

func prepareForkFiles(dir string, st config.State, what, remedy string) error {
	found := clone.Look(dir)
	if err := checkForkLinks(dir, found, st, what, remedy); err != nil {
		return err
	}
	if err := separateHardLinks(dir, found.Files, st); err != nil {
		return fmt.Errorf("give the fork its own copy of a hard-linked file: %w", err)
	}
	return nil
}

func separateHardLinks(dir string, files []string, st config.State) error {
	if st.Type == "postgres" {
		files = slices.DeleteFunc(files, func(file string) bool { return strings.HasPrefix(filepath.ToSlash(file), "state/") })
	}
	return clone.SeparateHardLinks(dir, files)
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

func checkForkLinks(dir string, found clone.Contents, st config.State, what, remedy string) error {
	if err := unlistedProblem(found.Unlisted, what, remedy); err != nil {
		return err
	}
	if len(found.Links) == 0 {
		return nil
	}
	if out, err := outsideLinks(dir, found.Links); err != nil {
		return err
	} else if len(out) > 0 {
		return linkProblem(out[0], what, remedy)
	}
	return linkProblem(checkDatabaseLinks(dir, st), what, remedy)
}

func outsideLinks(dir string, links []string) ([]*clone.LinkError, error) {
	var out []*clone.LinkError
	l := clone.NewLinks(dir)
	for _, link := range links {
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

func checkStateLinks(dir string) error {
	found := clone.Look(dir)
	const what, remedy = "the database can't be read without leaving doppel's data folder", "Check what made that. Doppel left it as it is."
	if err := unlistedProblem(found.Unlisted, "the state folder can't be checked for links", remedy); err != nil {
		return err
	}
	links := found.Links
	if len(links) == 0 {
		return nil
	}
	for i := range links {
		links[i] = filepath.Join(filepath.Base(dir), links[i])
	}
	out, err := outsideLinks(filepath.Dir(dir), links)
	if err != nil || len(out) == 0 {
		return err
	}
	return linkProblem(out[0], what, remedy)
}

func snapshotLinkProblem(name string, err error) error {
	return linkProblem(err, fmt.Sprintf("snapshot %q has a link that forks can't have a copy of", name),
		fmt.Sprintf("Change snapshot.setup to copy the data instead of linking to it, then take a new snapshot with: doppel snapshot %s --replace", name))
}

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

func closeFakes(fk *fakes.Set) error {
	return linkProblem(fk.Close(), "doppel's own folder for the fakes has a link in it", "Doppel changed and removed nothing there, and didn't save the fakes. Take out whatever makes that link.")
}

func unlistedProblem(folders []string, what, remedy string) error {
	if len(folders) == 0 {
		return nil
	}
	return errorf(ErrOutsideLink, "%s: doppel can't list the folder %s, so it can't tell whether a link in it leads to your original data. %s", what, filepath.ToSlash(folders[0]), remedy)
}

func (r *RunResult) noteLinks(dir string, found clone.Contents) {
	out, err := outsideLinks(dir, found.Links)
	if err != nil {
		r.Warnings = append(r.Warnings, "look for links that lead out of the fork: "+err.Error())
	}
	for _, link := range out {
		r.OutsideLinks = append(r.OutsideLinks, link.Describe())
	}
	for _, folder := range found.Unlisted {
		r.UnlistedFolders = append(r.UnlistedFolders, filepath.ToSlash(folder))
	}
	r.Warnings = append(r.Warnings, r.linkWarnings()...)
}

func (r *RunResult) linkWarnings() []string {
	var warnings []string
	for _, link := range r.OutsideLinks {
		warnings = append(warnings, fmt.Sprintf("run %d left a link that leads out of its fork: %s. Anything written there went to that place, not to the fork, and isn't compared. Doppel left the link as it is.", r.Run, link))
	}
	for _, folder := range r.UnlistedFolders {
		warnings = append(warnings, fmt.Sprintf("run %d left a folder that doppel can't list: %s. A link in it may lead out of the fork.", r.Run, folder))
	}
	return warnings
}
