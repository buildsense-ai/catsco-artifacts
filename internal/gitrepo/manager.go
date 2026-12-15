package gitrepo

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const (
	defaultBranch     = "main"
	authorName        = "catsco-artifacts"
	authorEmail       = "platform@catsco.local"
	maxExtractedFiles = 10000
	maxExtractedBytes = 128 << 20
)

// PushEvent describes a branch update received via git push.
type PushEvent struct {
	ArtifactID string
	Ref        string
	CommitSHA  string
}

// Manager owns bare Git repositories for Artifacts and exposes Smart HTTP
// handlers, release-directory committing, commit extraction, and forking.
type Manager struct {
	reposRoot string

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewManager constructs a bare Git repository Manager storing repositories
// under <dataDir>/repos/<artifactID>.git.
func NewManager(dataDir string) *Manager {
	return &Manager{
		reposRoot: filepath.Join(dataDir, "repos"),
		locks:     make(map[string]*sync.Mutex),
	}
}

func (m *Manager) lockArtifact(artifactID string) func() {
	m.mu.Lock()
	l, ok := m.locks[artifactID]
	if !ok {
		l = &sync.Mutex{}
		m.locks[artifactID] = l
	}
	m.mu.Unlock()

	l.Lock()
	return l.Unlock
}

// RepoPath returns the on-disk path of an Artifact's bare Git repository.
func (m *Manager) RepoPath(artifactID string) (string, error) {
	id := strings.TrimSpace(artifactID)
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return "", fmt.Errorf("invalid artifact id %q", artifactID)
	}
	return filepath.Join(m.reposRoot, id+".git"), nil
}

// InitRepo idempotently creates a bare Git repository for artifactID.
func (m *Manager) InitRepo(ctx context.Context, artifactID string) error {
	unlock := m.lockArtifact(artifactID)
	defer unlock()
	return m.initRepoLocked(ctx, artifactID)
}

func (m *Manager) initRepoLocked(ctx context.Context, artifactID string) error {
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(repoPath, "HEAD")); err == nil {
		return nil
	}
	if err := os.MkdirAll(m.reposRoot, 0o755); err != nil {
		return fmt.Errorf("create repos root: %w", err)
	}
	if _, err := runGitCmd(ctx, "", nil, nil, "init", "--bare", "--initial-branch="+defaultBranch, repoPath); err != nil {
		return fmt.Errorf("git init --bare: %w", err)
	}
	return nil
}

// DeleteRepo removes the bare Git repository for artifactID if present.
func (m *Manager) DeleteRepo(_ context.Context, artifactID string) error {
	unlock := m.lockArtifact(artifactID)
	defer unlock()
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(repoPath); err != nil {
		return fmt.Errorf("remove bare repo: %w", err)
	}
	return nil
}

// HeadCommit returns the commit SHA that HEAD currently resolves to, or an
// empty string if the repository has no commits yet.
func (m *Manager) HeadCommit(ctx context.Context, artifactID string) (string, error) {
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(repoPath, "HEAD")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	sha, err := m.resolveRef(ctx, repoPath, "HEAD")
	if err != nil {
		return "", nil
	}
	return sha, nil
}

// ForkRepo clones srcArtifactID's bare Git repository into dstArtifactID's bare
// repository without retaining any internal filesystem remote pointing to src.
func (m *Manager) ForkRepo(ctx context.Context, srcArtifactID, dstArtifactID string) error {
	if srcArtifactID == dstArtifactID {
		return errors.New("cannot fork repository onto itself")
	}
	first, second := srcArtifactID, dstArtifactID
	if second < first {
		first, second = second, first
	}
	unlock1 := m.lockArtifact(first)
	defer unlock1()
	unlock2 := m.lockArtifact(second)
	defer unlock2()

	srcPath, err := m.RepoPath(srcArtifactID)
	if err != nil {
		return err
	}
	dstPath, err := m.RepoPath(dstArtifactID)
	if err != nil {
		return err
	}

	if _, err := os.Stat(filepath.Join(srcPath, "HEAD")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m.initRepoLocked(ctx, dstArtifactID)
		}
		return err
	}

	if err := os.MkdirAll(m.reposRoot, 0o755); err != nil {
		return fmt.Errorf("create repos root: %w", err)
	}
	if _, err := runGitCmd(ctx, "", nil, nil, "clone", "--bare", srcPath, dstPath); err != nil {
		return fmt.Errorf("git clone --bare for fork: %w", err)
	}
	_, _ = runGitCmd(ctx, "", nil, nil, "--git-dir="+dstPath, "remote", "remove", "origin")
	return nil
}

// CommitReleaseDir commits the contents of releaseDir onto the default branch
// of artifactID's bare Git repository without creating a .git directory inside
// releaseDir. It implements release.SourceCommitter.
func (m *Manager) CommitReleaseDir(ctx context.Context, artifactID, releaseDir, message string) (string, error) {
	unlock := m.lockArtifact(artifactID)
	defer unlock()

	if err := m.initRepoLocked(ctx, artifactID); err != nil {
		return "", err
	}
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		return "", err
	}

	tmpDir, err := os.MkdirTemp("", "catsco-git-index-*")
	if err != nil {
		return "", fmt.Errorf("create temp index dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	indexPath := filepath.Join(tmpDir, "index")

	baseEnv := []string{
		"GIT_DIR=" + repoPath,
		"GIT_WORK_TREE=" + releaseDir,
		"GIT_INDEX_FILE=" + indexPath,
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
	}

	if _, err := runGitCmd(ctx, releaseDir, baseEnv, nil, "add", "-A", "-f"); err != nil {
		return "", fmt.Errorf("git add release dir: %w", err)
	}

	treeOut, err := runGitCmd(ctx, releaseDir, baseEnv, nil, "write-tree")
	if err != nil {
		return "", fmt.Errorf("git write-tree: %w", err)
	}
	treeSHA := strings.TrimSpace(treeOut)

	branchRef := m.defaultBranchRef(ctx, repoPath)
	parentSHA, _ := m.resolveRef(ctx, repoPath, branchRef)

	commitArgs := []string{"commit-tree", treeSHA}
	if parentSHA != "" {
		commitArgs = append(commitArgs, "-p", parentSHA)
	}
	if strings.TrimSpace(message) == "" {
		message = "deploy release"
	}
	commitArgs = append(commitArgs, "-m", message)

	commitOut, err := runGitCmd(ctx, releaseDir, baseEnv, nil, commitArgs...)
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %w", err)
	}
	commitSHA := strings.TrimSpace(commitOut)

	updateArgs := []string{"--git-dir=" + repoPath, "update-ref", branchRef, commitSHA}
	if parentSHA != "" {
		updateArgs = append(updateArgs, parentSHA)
	}
	if _, err := runGitCmd(ctx, "", nil, nil, updateArgs...); err != nil {
		return "", fmt.Errorf("git update-ref: %w", err)
	}

	return commitSHA, nil
}

// ServeInfoRefs handles GET /git/{repo}/info/refs?service=<service>.
func (m *Manager) ServeInfoRefs(w http.ResponseWriter, r *http.Request, artifactID, service string) {
	subcmd, err := serviceSubcmd(service)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if err := m.InitRepo(r.Context(), artifactID); err != nil {
		http.Error(w, "failed to prepare repository", http.StatusInternalServerError)
		return
	}
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		http.Error(w, "invalid repository", http.StatusBadRequest)
		return
	}

	var extraEnv []string
	if proto := strings.TrimSpace(r.Header.Get("Git-Protocol")); proto != "" {
		extraEnv = append(extraEnv, "GIT_PROTOCOL="+proto)
	}

	out, err := runGitCmdBytes(r.Context(), "", extraEnv, nil, subcmd, "--stateless-rpc", "--advertise-refs", repoPath)
	if err != nil {
		http.Error(w, "git advertise-refs failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-advertisement", service))
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	_, _ = io.WriteString(w, pktLine("# service="+service+"\n")+"0000")
	_, _ = w.Write(out)
}

// ServeUploadPack handles POST /git/{repo}/git-upload-pack.
func (m *Manager) ServeUploadPack(w http.ResponseWriter, r *http.Request, artifactID string) {
	if err := m.InitRepo(r.Context(), artifactID); err != nil {
		http.Error(w, "failed to prepare repository", http.StatusInternalServerError)
		return
	}
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		http.Error(w, "invalid repository", http.StatusBadRequest)
		return
	}

	bodyReader, closeBody, err := decodeRequestBody(r)
	if err != nil {
		http.Error(w, "invalid compressed request body", http.StatusBadRequest)
		return
	}
	defer closeBody()

	var extraEnv []string
	if proto := strings.TrimSpace(r.Header.Get("Git-Protocol")); proto != "" {
		extraEnv = append(extraEnv, "GIT_PROTOCOL="+proto)
	}

	out, err := runGitCmdBytes(r.Context(), "", extraEnv, bodyReader, "upload-pack", "--stateless-rpc", repoPath)
	if err != nil {
		http.Error(w, "git upload-pack failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// ServeReceivePack handles POST /git/{repo}/git-receive-pack and synchronously
// triggers onPush whenever a branch ref advances.
func (m *Manager) ServeReceivePack(w http.ResponseWriter, r *http.Request, artifactID string, onPush func(ctx context.Context, ev PushEvent) error) {
	unlock := m.lockArtifact(artifactID)
	defer unlock()

	if err := m.initRepoLocked(r.Context(), artifactID); err != nil {
		http.Error(w, "failed to prepare repository", http.StatusInternalServerError)
		return
	}
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		http.Error(w, "invalid repository", http.StatusBadRequest)
		return
	}

	bodyReader, closeBody, err := decodeRequestBody(r)
	if err != nil {
		http.Error(w, "invalid compressed request body", http.StatusBadRequest)
		return
	}
	defer closeBody()

	beforeRefs := m.listHeadRefs(r.Context(), repoPath)

	var extraEnv []string
	if proto := strings.TrimSpace(r.Header.Get("Git-Protocol")); proto != "" {
		extraEnv = append(extraEnv, "GIT_PROTOCOL="+proto)
	}

	out, err := runGitCmdBytes(r.Context(), "", extraEnv, bodyReader, "receive-pack", "--stateless-rpc", repoPath)
	if err != nil {
		http.Error(w, "git receive-pack failed", http.StatusInternalServerError)
		return
	}

	var pushErr error
	afterRefs := m.listHeadRefs(r.Context(), repoPath)
	updatedRef, updatedSHA := m.detectUpdatedBranch(r.Context(), repoPath, beforeRefs, afterRefs)
	if updatedRef != "" && updatedSHA != "" {
		headRef := m.defaultBranchRef(r.Context(), repoPath)
		if _, err := m.resolveRef(r.Context(), repoPath, headRef); err != nil {
			_, _ = runGitCmd(r.Context(), "", nil, nil, "--git-dir="+repoPath, "symbolic-ref", "HEAD", updatedRef)
		}
		if onPush != nil {
			pushErr = onPush(r.Context(), PushEvent{
				ArtifactID: artifactID,
				Ref:        updatedRef,
				CommitSHA:  updatedSHA,
			})
		}
	}

	if pushErr != nil {
		errLine := firstLine(pushErr.Error())
		w.Header().Set("X-Catsco-Release-Status", "failed")
		w.Header().Set("X-Catsco-Release-Error", errLine)
		out = injectSidebandNotice(
			out,
			"[catsco-artifacts] Release deployment failed: "+errLine,
			fmt.Sprintf("[catsco-artifacts] Previous live Release remains active. Run `artifact-cli logs %s` to inspect full logs.", artifactID),
		)
	}

	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
}

// ExtractCommit exports the tree for commitSHA from artifactID's bare Git
// repository into destDir without any .git metadata. It only reads immutable
// Git objects by SHA and does not acquire the per-artifact write lock, so it
// is safe to call from ServeReceivePack's onPush callback.
func (m *Manager) ExtractCommit(ctx context.Context, artifactID, commitSHA, destDir string) error {
	repoPath, err := m.RepoPath(artifactID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(commitSHA) == "" {
		return errors.New("empty commit SHA")
	}
	tarBytes, err := runGitCmdBytes(ctx, "", nil, nil, "--git-dir="+repoPath, "archive", "--format=tar", commitSHA)
	if err != nil {
		return fmt.Errorf("git archive %s: %w", commitSHA, err)
	}
	return extractTarStream(bytes.NewReader(tarBytes), destDir)
}

func (m *Manager) listHeadRefs(ctx context.Context, repoPath string) map[string]string {
	out, err := runGitCmd(ctx, "", nil, nil, "--git-dir="+repoPath, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads")
	refs := make(map[string]string)
	if err != nil {
		return refs
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) == 2 {
			refs[parts[0]] = parts[1]
		}
	}
	return refs
}

func (m *Manager) detectUpdatedBranch(ctx context.Context, repoPath string, before, after map[string]string) (string, string) {
	headRef := m.defaultBranchRef(ctx, repoPath)
	if newSHA, ok := after[headRef]; ok && newSHA != "" && before[headRef] != newSHA {
		return headRef, newSHA
	}
	var changed []string
	for ref, newSHA := range after {
		if newSHA != "" && before[ref] != newSHA {
			changed = append(changed, ref)
		}
	}
	if len(changed) == 0 {
		return "", ""
	}
	sort.Strings(changed)
	return changed[0], after[changed[0]]
}

func extractTarStream(r io.Reader, destDir string) error {
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create release directory: %w", err)
	}
	tr := tar.NewReader(r)
	var fileCount int
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read git archive tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}

		cleanRel, skip, err := cleanRelPath(hdr.Name)
		if err != nil {
			return err
		}
		if skip {
			continue
		}

		targetPath, err := safeJoinPath(destDir, cleanRel)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return fmt.Errorf("create dir %q: %w", cleanRel, err)
			}
		case tar.TypeReg:
			fileCount++
			if fileCount > maxExtractedFiles {
				return fmt.Errorf("repository exceeds maximum file count (%d)", maxExtractedFiles)
			}
			n, err := writeFileWithBudget(targetPath, tr, maxExtractedBytes-totalBytes)
			if err != nil {
				return fmt.Errorf("extract %q: %w", cleanRel, err)
			}
			totalBytes += n
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("symlinks and hardlinks are not allowed in Artifact releases (%q)", cleanRel)
		}
	}
	return nil
}

func cleanRelPath(raw string) (string, bool, error) {
	p := strings.ReplaceAll(raw, "\\", "/")
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	if p == "" || p == "." || p == "/" {
		return "", true, nil
	}
	if strings.HasPrefix(p, "/") {
		return "", false, fmt.Errorf("path %q must be relative", raw)
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "", true, nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, fmt.Errorf("path %q escapes release root", raw)
	}
	return cleaned, false, nil
}

func safeJoinPath(destDir, relPath string) (string, error) {
	base := filepath.Clean(destDir)
	full := filepath.Join(base, filepath.FromSlash(relPath))
	rel, err := filepath.Rel(base, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes release root", relPath)
	}
	return full, nil
}

func writeFileWithBudget(targetPath string, r io.Reader, remainingBudget int64) (int64, error) {
	if remainingBudget < 0 {
		return 0, fmt.Errorf("repository exceeds maximum uncompressed size (%d bytes)", maxExtractedBytes)
	}
	if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
		return 0, err
	}
	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return 0, err
	}
	limited := io.LimitReader(r, remainingBudget+1)
	n, copyErr := io.Copy(f, limited)
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if closeErr != nil {
		return n, closeErr
	}
	if n > remainingBudget {
		return n, fmt.Errorf("repository exceeds maximum uncompressed size (%d bytes)", maxExtractedBytes)
	}
	return n, nil
}

func (m *Manager) defaultBranchRef(ctx context.Context, repoPath string) string {
	out, err := runGitCmd(ctx, "", nil, nil, "--git-dir="+repoPath, "symbolic-ref", "HEAD")
	if err == nil {
		if ref := strings.TrimSpace(out); ref != "" {
			return ref
		}
	}
	return "refs/heads/" + defaultBranch
}

func (m *Manager) resolveRef(ctx context.Context, repoPath, ref string) (string, error) {
	out, err := runGitCmd(ctx, "", nil, nil, "--git-dir="+repoPath, "rev-parse", "--verify", ref)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func serviceSubcmd(service string) (string, error) {
	switch service {
	case "git-upload-pack":
		return "upload-pack", nil
	case "git-receive-pack":
		return "receive-pack", nil
	default:
		return "", fmt.Errorf("unsupported git service %q", service)
	}
}

func pktLine(payload string) string {
	return fmt.Sprintf("%04x%s", len(payload)+4, payload)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

// injectSidebandNotice splices channel-2 (remote stderr) pkt-line messages
// before the trailing flush packet ("0000") of a sideband-framed receive-pack
// response so `git push` prints actionable Release failure diagnostics directly
// to the caller's terminal.
func injectSidebandNotice(out []byte, lines ...string) []byte {
	if len(out) < 9 || !bytes.HasSuffix(out, []byte("0000")) {
		return out
	}
	// Side-band packets begin with a 4-hex length followed by channel byte 1, 2, or 3.
	ch := out[4]
	if ch != 1 && ch != 2 && ch != 3 {
		return out
	}
	var buf bytes.Buffer
	buf.Write(out[:len(out)-4])
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		buf.WriteString(pktLine("\x02" + line + "\n"))
	}
	buf.WriteString("0000")
	return buf.Bytes()
}

func decodeRequestBody(r *http.Request) (io.Reader, func(), error) {
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Content-Encoding")), "gzip") {
		gzr, err := gzip.NewReader(r.Body)
		if err != nil {
			return nil, func() {}, err
		}
		return gzr, func() { _ = gzr.Close() }, nil
	}
	return r.Body, func() {}, nil
}

func runGitCmd(ctx context.Context, dir string, extraEnv []string, stdin io.Reader, args ...string) (string, error) {
	b, err := runGitCmdBytes(ctx, dir, extraEnv, stdin, args...)
	return string(b), err
}

func runGitCmdBytes(ctx context.Context, dir string, extraEnv []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if len(extraEnv) > 0 {
		cmd.Env = append(cmd.Env, extraEnv...)
	}
	if stdin != nil {
		cmd.Stdin = stdin
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, errors.New(errMsg)
	}
	return stdout.Bytes(), nil
}
