package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type GitBranchState struct {
	Available      bool     `json:"available"`
	RepositoryRoot string   `json:"repositoryRoot"`
	CurrentBranch  string   `json:"currentBranch"`
	Branches       []string `json:"branches"`
}

func (m *Manager) GetProjectGitBranchState(projectID string) (*GitBranchState, error) {
	m.gitMu.Lock()
	defer m.gitMu.Unlock()

	folder, err := m.projectFolder(projectID)
	if err != nil {
		return nil, err
	}
	return readGitBranchState(folder)
}

func (m *Manager) SwitchProjectGitBranch(projectID, branchName string) (*GitBranchState, error) {
	m.gitMu.Lock()
	defer m.gitMu.Unlock()

	folder, err := m.projectFolder(projectID)
	if err != nil {
		return nil, err
	}
	state, err := readGitBranchState(folder)
	if err != nil {
		return nil, err
	}
	if !state.Available {
		return nil, errors.New("project folder is not inside a Git working tree")
	}
	if branchName == "" {
		return nil, errors.New("choose a local branch")
	}
	if state.CurrentBranch == branchName {
		return state, nil
	}
	if !containsBranch(state.Branches, branchName) {
		return nil, fmt.Errorf("branch %q is not an existing local branch", branchName)
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("Git is not available on PATH: %w", err)
	}
	status, err := runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("check the Git working tree before switching branches: %w", err)
	}
	if status != "" {
		return nil, errors.New("working tree has uncommitted changes; commit or move them before switching branches")
	}
	if _, err := runGit(gitPath, state.RepositoryRoot, "switch", "--ignore-other-worktrees", "--no-guess", "--", branchName); err != nil {
		return nil, fmt.Errorf("switch to branch %q: %w", branchName, err)
	}
	return readGitBranchState(folder)
}

func (m *Manager) SyncProjectGitWithMain(projectID string) (*GitBranchState, error) {
	m.gitMu.Lock()
	defer m.gitMu.Unlock()

	folder, err := m.projectFolder(projectID)
	if err != nil {
		return nil, err
	}
	state, err := readGitBranchState(folder)
	if err != nil {
		return nil, err
	}
	if !state.Available {
		return nil, errors.New("project folder is not inside a Git working tree")
	}
	if state.CurrentBranch == "" {
		return nil, errors.New("sync with main requires a checked-out branch; the working tree is detached")
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("Git is not available on PATH: %w", err)
	}
	status, err := runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("check the Git working tree before syncing: %w", err)
	}
	if status != "" {
		return nil, errors.New("working tree has uncommitted changes; commit or move them before syncing with main")
	}
	inProgress, err := gitOperationInProgress(gitPath, state.RepositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("check for another Git operation before syncing: %w", err)
	}
	if inProgress {
		return nil, errors.New("another Git operation is in progress; finish or abort it before syncing with main")
	}

	if err := runGitQuiet(gitPath, state.RepositoryRoot, "fetch", "--no-tags", "origin", "refs/heads/main"); err != nil {
		return nil, errors.New("fetch origin/main failed; check that the origin remote has a reachable main branch")
	}

	currentBranch, err := runGit(gitPath, state.RepositoryRoot, "branch", "--show-current")
	if err != nil {
		return nil, errors.New("could not confirm the checked-out branch after fetching origin/main")
	}
	if currentBranch != state.CurrentBranch {
		return nil, errors.New("the checked-out branch changed while fetching; no merge was attempted")
	}
	status, err = runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, errors.New("could not confirm the Git working tree after fetching origin/main")
	}
	if status != "" {
		return nil, errors.New("the working tree changed while fetching; no merge was attempted")
	}

	if err := runGitQuiet(gitPath, state.RepositoryRoot, "merge", "--no-edit", "FETCH_HEAD"); err != nil {
		unmerged, unmergedErr := runGit(gitPath, state.RepositoryRoot, "ls-files", "--unmerged")
		conflicted := unmergedErr == nil && unmerged != ""
		if gitRefExists(gitPath, state.RepositoryRoot, "MERGE_HEAD") {
			if abortErr := runGitQuiet(gitPath, state.RepositoryRoot, "merge", "--abort"); abortErr != nil {
				return nil, errors.New("merge of origin/main failed and Git could not abort it; finish or abort the merge manually")
			}
		}
		if conflicted {
			return nil, errors.New("merge of origin/main conflicted; the merge was aborted and the checked-out branch was left unchanged")
		}
		return nil, errors.New("merge of origin/main failed; any in-progress merge was aborted")
	}

	return readGitBranchState(folder)
}

func (m *Manager) SyncProjectGitBranchesWithLatestMain(projectID string) (*GitBranchState, error) {
	m.gitMu.Lock()
	defer m.gitMu.Unlock()

	folder, err := m.projectFolder(projectID)
	if err != nil {
		return nil, err
	}
	state, err := readGitBranchState(folder)
	if err != nil {
		return nil, err
	}
	if !state.Available {
		return nil, errors.New("project folder is not inside a Git working tree")
	}
	if state.CurrentBranch == "" {
		return nil, errors.New("sync both branches requires a checked-out branch; the working tree is detached")
	}

	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("Git is not available on PATH: %w", err)
	}
	status, err := runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("check the Git working tree before syncing both branches: %w", err)
	}
	if status != "" {
		return nil, errors.New("working tree has uncommitted changes; commit or move them before syncing both branches")
	}
	inProgress, err := gitOperationInProgress(gitPath, state.RepositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("check for another Git operation before syncing both branches: %w", err)
	}
	if inProgress {
		return nil, errors.New("another Git operation is in progress; finish or abort it before syncing both branches")
	}

	if err := runGitQuiet(gitPath, state.RepositoryRoot, "fetch", "--no-tags", "origin", "refs/heads/main:refs/remotes/origin/main"); err != nil {
		return nil, errors.New("fetch origin/main failed; check that the origin remote has a reachable main branch")
	}

	currentBranch, err := runGit(gitPath, state.RepositoryRoot, "branch", "--show-current")
	if err != nil {
		return nil, errors.New("could not confirm the checked-out branch after fetching origin/main")
	}
	if currentBranch != state.CurrentBranch {
		return nil, errors.New("the checked-out branch changed while fetching; no merge was attempted")
	}
	status, err = runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, errors.New("could not confirm the Git working tree after fetching origin/main")
	}
	if status != "" {
		return nil, errors.New("the working tree changed while fetching; no merge was attempted")
	}
	inProgress, err = gitOperationInProgress(gitPath, state.RepositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("check for another Git operation after fetching origin/main: %w", err)
	}
	if inProgress {
		return nil, errors.New("another Git operation started while fetching origin/main; no merge was attempted")
	}

	if currentBranch == "main" {
		if err := runGitQuiet(gitPath, state.RepositoryRoot, "merge", "--ff-only", "refs/remotes/origin/main"); err != nil {
			return nil, errors.New("local main cannot be fast-forwarded to origin/main; local commits were left unchanged")
		}
		return readGitBranchState(folder)
	}

	if err := updateLocalMainFromOrigin(gitPath, state.RepositoryRoot); err != nil {
		return nil, err
	}

	currentBranch, err = runGit(gitPath, state.RepositoryRoot, "branch", "--show-current")
	if err != nil || currentBranch != state.CurrentBranch {
		return nil, errors.New("the checked-out branch changed while updating local main; no merge was attempted")
	}
	status, err = runGit(gitPath, state.RepositoryRoot, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return nil, errors.New("could not confirm the Git working tree before merging local main")
	}
	if status != "" {
		return nil, errors.New("the working tree changed while updating local main; no merge was attempted")
	}
	inProgress, err = gitOperationInProgress(gitPath, state.RepositoryRoot)
	if err != nil {
		return nil, fmt.Errorf("check for another Git operation before merging local main: %w", err)
	}
	if inProgress {
		return nil, errors.New("another Git operation started while updating local main; no merge was attempted")
	}

	if err := runGitQuiet(gitPath, state.RepositoryRoot, "merge", "--no-edit", "refs/heads/main"); err != nil {
		unmerged, unmergedErr := runGit(gitPath, state.RepositoryRoot, "ls-files", "--unmerged")
		conflicted := unmergedErr == nil && unmerged != ""
		if gitRefExists(gitPath, state.RepositoryRoot, "MERGE_HEAD") {
			if abortErr := runGitQuiet(gitPath, state.RepositoryRoot, "merge", "--abort"); abortErr != nil {
				return nil, errors.New("merge of local main failed and Git could not abort it; finish or abort the merge manually")
			}
		}
		if conflicted {
			return nil, errors.New("merge of local main conflicted; the merge was aborted and the checked-out branch was left unchanged")
		}
		return nil, errors.New("merge of local main failed; any in-progress merge was aborted")
	}

	return readGitBranchState(folder)
}

func updateLocalMainFromOrigin(gitPath, repositoryRoot string) error {
	remoteMain, err := runGit(gitPath, repositoryRoot, "rev-parse", "--verify", "refs/remotes/origin/main^{commit}")
	if err != nil {
		return errors.New("origin/main was unavailable after fetch; local main was left unchanged")
	}
	localMain, err := runGit(gitPath, repositoryRoot, "rev-parse", "--verify", "refs/heads/main^{commit}")
	if err != nil {
		if gitRefExists(gitPath, repositoryRoot, "refs/heads/main") {
			return errors.New("local main could not be read; it was left unchanged")
		}
		if err := runGitQuiet(gitPath, repositoryRoot, "branch", "--track", "main", "refs/remotes/origin/main"); err != nil {
			return errors.New("could not create local main from origin/main")
		}
		return nil
	}
	if localMain == remoteMain {
		return nil
	}

	localIsAncestor, err := gitIsAncestor(gitPath, repositoryRoot, "refs/heads/main", "refs/remotes/origin/main")
	if err != nil {
		return fmt.Errorf("compare local main with origin/main: %w", err)
	}
	if localIsAncestor {
		if err := runGitQuiet(gitPath, repositoryRoot, "update-ref", "refs/heads/main", remoteMain, localMain); err != nil {
			return errors.New("local main changed while updating to origin/main; it was left unchanged")
		}
		return nil
	}

	originIsAncestor, err := gitIsAncestor(gitPath, repositoryRoot, "refs/remotes/origin/main", "refs/heads/main")
	if err != nil {
		return fmt.Errorf("compare origin/main with local main: %w", err)
	}
	if originIsAncestor {
		return nil
	}
	return errors.New("local main and origin/main have diverged; local main was left unchanged")
}

func gitIsAncestor(gitPath, repositoryRoot, ancestor, descendant string) (bool, error) {
	err := exec.Command(gitPath, "-C", repositoryRoot, "merge-base", "--is-ancestor", ancestor, descendant).Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor failed: %w", err)
}

func (m *Manager) projectFolder(projectID string) (string, error) {
	m.mu.RLock()
	project, exists := m.projects[projectID]
	m.mu.RUnlock()
	if !exists {
		return "", fmt.Errorf("project %q is not loaded; add its folder first", projectID)
	}
	return project.Folder, nil
}

func readGitBranchState(folder string) (*GitBranchState, error) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return nil, fmt.Errorf("Git is not available on PATH: %w", err)
	}
	repositoryRoot, err := runGit(gitPath, folder, "rev-parse", "--show-toplevel")
	if err != nil {
		return &GitBranchState{Branches: []string{}}, nil
	}
	currentBranch, err := runGit(gitPath, repositoryRoot, "branch", "--show-current")
	if err != nil {
		return nil, fmt.Errorf("read current Git branch: %w", err)
	}
	branchOutput, err := runGit(gitPath, repositoryRoot, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("list local Git branches: %w", err)
	}
	branches := []string{}
	for _, branch := range strings.Split(branchOutput, "\n") {
		if branch = strings.TrimSpace(branch); branch != "" {
			branches = append(branches, branch)
		}
	}
	sort.Strings(branches)
	return &GitBranchState{
		Available:      true,
		RepositoryRoot: repositoryRoot,
		CurrentBranch:  currentBranch,
		Branches:       branches,
	}, nil
}

func containsBranch(branches []string, candidate string) bool {
	for _, branch := range branches {
		if branch == candidate {
			return true
		}
	}
	return false
}

func runGit(gitPath, folder string, args ...string) (string, error) {
	commandArgs := []string{"-C", folder}
	commandArgs = append(commandArgs, args...)
	output, err := exec.Command(gitPath, commandArgs...).CombinedOutput()
	if err != nil {
		details := strings.TrimSpace(string(output))
		if details == "" {
			return "", fmt.Errorf("%s: %w", strings.Join(args, " "), err)
		}
		return "", fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, details)
	}
	return strings.TrimSpace(string(output)), nil
}

func runGitQuiet(gitPath, folder string, args ...string) error {
	commandArgs := append([]string{"-C", folder}, args...)
	return exec.Command(gitPath, commandArgs...).Run()
}

func gitRefExists(gitPath, folder, ref string) bool {
	return runGitQuiet(gitPath, folder, "rev-parse", "--quiet", "--verify", ref) == nil
}

func gitOperationInProgress(gitPath, repositoryRoot string) (bool, error) {
	for _, ref := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"} {
		if gitRefExists(gitPath, repositoryRoot, ref) {
			return true, nil
		}
	}
	for _, stateDirectory := range []string{"rebase-merge", "rebase-apply"} {
		path, err := runGit(gitPath, repositoryRoot, "rev-parse", "--git-path", stateDirectory)
		if err != nil {
			return false, err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(repositoryRoot, path)
		}
		if _, err := os.Stat(path); err == nil {
			return true, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}
