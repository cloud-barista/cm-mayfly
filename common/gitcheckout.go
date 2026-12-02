package common

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitOutputInDir runs git with the given arguments inside dir and returns its
// standard output.
//
// The directory is handed to the process as its working directory rather than
// interpolated into a `cd <dir> && git …` shell command. Callers build the path
// from $HOME, and a shell would re-parse whatever that contains — a space alone
// breaks the unquoted form, and a $(…) sequence in it would be executed.
// Dropping the shell removes the question entirely.
//
// When git fails, the returned error carries what git printed on stderr. An
// exec.ExitError on its own renders as "exit status 1", which tells the user
// nothing about why a checkout or fetch was refused.
func GitOutputInDir(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- arguments are passed as a vector, never re-parsed by a shell
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				return out, fmt.Errorf("%w: %s", err, msg)
			}
		}
	}
	return out, err
}

// GitCheckoutVersion reports which release a git checkout is sitting on.
//
// It returns the tag HEAD points at exactly, and the HEAD commit hash. When
// HEAD is not on a tag the tag is empty and only the commit is filled in, so a
// caller can tell "on release X" from "on some arbitrary commit" without
// parsing anything. A directory that is not a git repository is an error.
//
// This is the single place the `--tags` rule is written down. cb-tumblebug
// publishes its release tags as *lightweight* tags, and `git describe
// --exact-match` on its own considers annotated tags only. Without --tags the
// tag is never found, so a correctly checked-out release still reports its
// commit hash — and every caller that compares that against a wanted version
// concludes the checkout is wrong. Both the interactive `setup tumblebug-init`
// flow and the unattended OpenBao initialization path call in here rather than
// spelling the git invocation out twice, because getting it wrong twice is
// exactly what happened before.
func GitCheckoutVersion(dir string) (tag string, commit string, err error) {
	gitDir := filepath.Join(dir, ".git")
	if _, statErr := os.Stat(gitDir); statErr != nil {
		return "", "", fmt.Errorf("%s is not a git repository", dir)
	}

	out, err := GitOutputInDir(dir, "rev-parse", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("could not read HEAD of %s: %w", dir, err)
	}
	commit = strings.TrimSpace(string(out))
	if commit == "" {
		return "", "", fmt.Errorf("could not read HEAD of %s: empty output", dir)
	}

	// --tags: see the note above. Removing it silently breaks every caller.
	out, err = GitOutputInDir(dir, "describe", "--exact-match", "--tags", "HEAD")
	if err != nil {
		// HEAD is not on a tag. That is a normal state, not a failure — the
		// caller decides what to do with a checkout that is off-release.
		return "", commit, nil
	}
	return strings.TrimSpace(string(out)), commit, nil
}

// GitWorkTreeClean reports whether a checkout has no uncommitted changes and no
// untracked files. Switching tags underneath local edits would either fail or
// carry them onto another release, so callers check this before checking out.
func GitWorkTreeClean(dir string) (bool, error) {
	out, err := GitOutputInDir(dir, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("could not read the status of %s: %w", dir, err)
	}
	return strings.TrimSpace(string(out)) == "", nil
}

// GitTagExists reports whether tag is present in the local checkout.
func GitTagExists(dir, tag string) bool {
	out, err := GitOutputInDir(dir, "tag", "-l", tag)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == tag
}

// GitFetchTag fetches a single release tag from the checkout's origin remote.
//
// A cb-tumblebug checkout is cloned once and then reused across lineup
// upgrades, so the tag a newer docker-compose.yaml asks for is usually not in
// it yet. Only that one tag is fetched: pulling every tag is slower and could
// collide with tags the user created locally. After a successful fetch the tag
// is checked again, so a name that does not exist upstream is reported here
// rather than surfacing later as a failed checkout.
func GitFetchTag(dir, tag string) error {
	if _, err := GitOutputInDir(dir, "fetch", "--no-tags", "origin", "tag", tag); err != nil {
		return fmt.Errorf("could not fetch tag %s from origin into %s: %w", tag, dir, err)
	}
	if !GitTagExists(dir, tag) {
		return fmt.Errorf("tag %s is still not present in %s after fetching from origin", tag, dir)
	}
	return nil
}
