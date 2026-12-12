package execution

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"shephrd/internal/fault"
	"shephrd/internal/gitcmd"
)

func RemoveWorkspace(req RemoveRequest) error {
	present, err := inspectWorkspace(req)
	if err != nil || !present {
		return err
	}
	if !req.Force {
		return fault.New("invalid_state", "forced workspace removal requires explicit discard")
	}
	if err := SetReadOnly(req.Path, false); err != nil {
		return err
	}
	if req.Branch == "" {
		return os.RemoveAll(req.Path)
	}
	_, err = gitcmd.Run(req.Repo, "worktree", "remove", "--force", "--", req.Path)
	return err
}

func ReleaseWorkspace(req RemoveRequest) error {
	present, err := inspectWorkspace(req)
	if err != nil || !present {
		return err
	}
	if req.Branch == "" {
		if err := os.Remove(req.Path); err != nil {
			return fault.New("workspace_dirty", "cannot remove the scratch directory as empty; inspect its contents: %v", err)
		}
		return nil
	}
	if err := checkReleaseHead(req); err != nil {
		return err
	}
	files, err := releaseFiles(req)
	if err != nil {
		return err
	}
	dirs, err := releaseDirectories(req.Path)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if dir.Mode&0o200 == 0 {
			if err := os.Chmod(dir.Path, dir.Mode|0o200); err != nil {
				return err
			}
		}
	}
	for _, file := range files {
		if !matchesSnapshot(req.Path, file) {
			return dirtyFile("changed report", file.Path)
		}
		if err := os.Remove(filepath.Join(req.Path, file.Path)); err != nil {
			return err
		}
	}
	if present, err := inspectWorkspace(req); err != nil || !present {
		return err
	}
	if err := checkReleaseHead(req); err != nil {
		return err
	}
	req.Reports = nil
	if _, err := releaseFiles(req); err != nil {
		return err
	}
	if _, err := gitcmd.Run(req.Repo, "worktree", "remove", "--", req.Path); err != nil {
		return fault.New("workspace_release_failed", "Git did not confirm removal; inspect the worktree and reconcile: %v", err)
	}
	return nil
}

type workspaceDir struct {
	Path string
	Mode fs.FileMode
}

func releaseDirectories(workspace string) ([]workspaceDir, error) {
	var dirs []workspaceDir
	err := filepath.WalkDir(workspace, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Join(workspace, ".git") && entry.Type().IsRegular() {
			return nil
		}
		if strings.EqualFold(entry.Name(), ".git") || !entry.IsDir() && !entry.Type().IsRegular() && entry.Type()&fs.ModeSymlink == 0 {
			return dirtyFile("nested Git metadata or special file", path)
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			dirs = append(dirs, workspaceDir{Path: path, Mode: info.Mode().Perm()})
		}
		return nil
	})
	return dirs, err
}

func inspectWorkspace(req RemoveRequest) (bool, error) {
	mismatch := func(reason string) (bool, error) {
		return false, fault.New("workspace_mismatch", "%s; inspect the recorded workspace and its Git registration before reconciling", reason)
	}
	if !filepath.IsAbs(req.Path) || filepath.Clean(req.Path) != req.Path || req.Path == string(filepath.Separator) {
		return mismatch("workspace path is not an exact absolute path")
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(req.Path)); err != nil || parent != filepath.Dir(req.Path) {
		return mismatch("workspace parent path cannot be verified")
	}
	info, err := os.Lstat(req.Path)
	present := err == nil
	if !present && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if present && !info.IsDir() {
		return mismatch("workspace path is not a directory")
	}
	if req.Branch == "" {
		return present, nil
	}
	list, err := gitcmd.Run(req.Repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return false, err
	}
	var registered bool
	for _, record := range strings.Split(list, "\x00\x00") {
		fields := strings.Split(record, "\x00")
		if fields[0] != "worktree "+req.Path {
			continue
		}
		if !present {
			return mismatch("workspace path is absent but still registered")
		}
		for _, field := range fields[1:] {
			if field == "branch refs/heads/"+req.Branch {
				registered = true
			}
			if !req.Force && (field == "locked" || strings.HasPrefix(field, "locked ")) {
				return false, fault.New("workspace_locked", "Git worktree is locked; inspect the lock before reconciling")
			}
		}
	}
	if !present {
		return false, nil
	}
	if !registered {
		return mismatch("workspace path and branch do not match a linked worktree registration")
	}
	if !req.Force && !objectID.MatchString(req.Base) {
		return mismatch("attempt base is unknown")
	}
	if err := VerifyWorkspace(req.Repo, req.Path, req.Branch, req.Base); err != nil {
		return false, err
	}
	gitFile := filepath.Join(req.Path, ".git")
	if info, err := os.Lstat(gitFile); err != nil || !info.Mode().IsRegular() {
		return mismatch("workspace does not have a regular Git link file")
	}
	gitDir, err := gitcmd.Run(req.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return mismatch("workspace Git directory cannot be verified")
	}
	backlink := filepath.Join(gitDir, "gitdir")
	if info, err := os.Lstat(backlink); err != nil || !info.Mode().IsRegular() {
		return mismatch("workspace Git backlink cannot be verified")
	}
	body, err := os.ReadFile(backlink)
	if err != nil {
		return mismatch("workspace Git backlink cannot be read")
	}
	linked := strings.TrimRight(string(body), "\r\n")
	if linked != "" && !filepath.IsAbs(linked) {
		linked = filepath.Join(gitDir, linked)
	}
	if linked != gitFile {
		return mismatch("workspace Git metadata points to a different path")
	}
	return true, nil
}

func checkReleaseHead(req RemoveRequest) error {
	head, err := gitcmd.Run(req.Path, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return err
	}
	if head != req.Base && head != req.AcceptedCommit {
		return fault.New("workspace_unproved", "HEAD %s is not the recorded base or accepted seal; inspect and preserve its commits", head)
	}
	gitDir, err := gitcmd.Run(req.Path, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "REBASE_HEAD", "rebase-merge", "rebase-apply", "sequencer", "BISECT_START"} {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); !errors.Is(err, os.ErrNotExist) {
			return fault.New("workspace_busy", "Git operation state %s may be present; inspect it before reconciling", name)
		}
	}
	return nil
}

func releaseFiles(req RemoveRequest) ([]ReportSnapshot, error) {
	index, err := gitcmd.Run(req.Path, "ls-files", "-v", "-z")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(index, "\x00") {
		if entry != "" && entry[0] != 'H' {
			return nil, fault.New("workspace_dirty", "the Git index has unresolved or hidden entries; inspect it before reconciling")
		}
	}
	status, err := gitcmd.Run(req.Path, "--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.filemode=true", "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--ignored=traditional", "--ignore-submodules=none", "--no-renames")
	if err != nil {
		return nil, err
	}
	var files []ReportSnapshot
	for _, entry := range strings.Split(status, "\x00") {
		if entry == "" {
			continue
		}
		if len(entry) < 4 || entry[2] != ' ' {
			return nil, fault.New("workspace_dirty", "cannot interpret Git status; inspect the workspace before reconciling")
		}
		name := entry[3:]
		kind := "tracked"
		switch entry[:2] {
		case "??":
			kind = "untracked"
		case "!!":
			kind = "ignored"
		}
		var snapshot *ReportSnapshot
		if kind != "tracked" {
			for _, file := range req.Reports {
				if file.Path == name && matchesSnapshot(req.Path, file) {
					snapshot = &file
					break
				}
			}
		}
		if snapshot == nil {
			return nil, dirtyFile(kind, name)
		}
		files = append(files, *snapshot)
	}
	return files, nil
}

func dirtyFile(kind, name string) error {
	return fault.New("workspace_dirty", "the workspace has uncommitted changes (%s: %q); save the work and reconcile", kind, name)
}

func matchesSnapshot(workspace string, snapshot ReportSnapshot) bool {
	path := filepath.Join(workspace, snapshot.Path)
	if !filepath.IsLocal(snapshot.Path) || snapshot.Size < 0 || snapshot.Size > MaxReportFile {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(path); err != nil || resolved != path {
		return false
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != snapshot.Size {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, snapshot.Size+1))
	return err == nil && n == snapshot.Size && fmt.Sprintf("%x", hash.Sum(nil)) == snapshot.Digest
}
