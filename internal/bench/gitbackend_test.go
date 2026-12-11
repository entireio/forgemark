package bench

import (
	"math/rand"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v6/plumbing"
	formatcfg "github.com/go-git/go-git/v6/plumbing/format/config"
)

// serveGitHTTPBackend serves a bare repository that the git binary made, in
// format, through git-http-backend. The repository has two commits on main,
// so a depth-1 clone gets a shallow boundary.
func serveGitHTTPBackend(t *testing.T, format formatcfg.ObjectFormat) (url, bare string) {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git is not available: %v", err)
	}
	cgiPath := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := exec.LookPath(cgiPath); err != nil {
		t.Skipf("git-http-backend is not available: %v", err)
	}
	root := t.TempDir()
	bare = filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	gitIn := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=forgemark", "-c", "user.email=forgemark@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitIn(root, "init", "--quiet", "--bare", "--initial-branch=main", "--object-format="+format.String(), bare)
	gitIn(bare, "config", "http.receivepack", "true")
	gitIn(root, "init", "--quiet", "--initial-branch=main", "--object-format="+format.String(), work)
	gitIn(work, "commit", "--quiet", "--allow-empty", "-m", "first")
	gitIn(work, "commit", "--quiet", "--allow-empty", "-m", "second")
	gitIn(work, "push", "--quiet", bare, "main")

	srv := httptest.NewServer(&cgi.Handler{
		Path: cgiPath,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	})
	t.Cleanup(srv.Close)
	return srv.URL, bare
}

// A session shallow-clones, pushes a new branch and deletes it against the
// git binary's own server, in both object formats.
func TestSessionAgainstGitHTTPBackend(t *testing.T) {
	t.Parallel()
	for _, format := range []formatcfg.ObjectFormat{formatcfg.SHA1, formatcfg.SHA256} {
		t.Run(format.String(), func(t *testing.T) {
			t.Parallel()
			url, bare := serveGitHTTPBackend(t, format)
			sess := &sessionConfig{cloneConfig: cloneConfig{cloneDepth: 1}, commits: 1}
			a, err := newAgent(0, "remote.git", url, "refs/forgemark/fmX-c1-a0", format,
				&CommitConfig{FilesMin: 1, FilesMax: 1, FileSize: 16},
				staticCreds{username: "u", password: "p"}, &http.Client{}, nil, nil, sess, nil)
			if err != nil {
				t.Fatal(err)
			}
			repo, branch, err := a.cloneSession(t.Context())
			if err != nil {
				t.Fatalf("shallow clone: %v", err)
			}
			if branch != plumbing.NewBranchReferenceName("main") {
				t.Fatalf("cloned branch %s, want main", branch)
			}
			a.repo = repo
			if err := a.commit(rand.New(rand.NewSource(1)), 0); err != nil {
				t.Fatal(err)
			}
			head, err := repo.Head()
			if err != nil {
				t.Fatal(err)
			}

			const sessRef = "refs/heads/session"
			if err := a.pushRef(t.Context(), branch, sessRef); err != nil {
				t.Fatalf("push: %v", err)
			}
			got, err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", sessRef).Output()
			if err != nil {
				t.Fatalf("the remote has no %s after the push: %v", sessRef, err)
			}
			if strings.TrimSpace(string(got)) != head.Hash().String() {
				t.Errorf("the remote has %s at %s, want %s", sessRef, got, head.Hash())
			}

			a.deleteRef(sessRef)
			if err := exec.Command("git", "--git-dir", bare, "rev-parse", "--verify", "--quiet", sessRef).Run(); err == nil {
				t.Errorf("the remote still has %s after the delete", sessRef)
			}
		})
	}
}
