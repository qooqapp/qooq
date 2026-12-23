package watcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
	cryptossh "golang.org/x/crypto/ssh"

	"github.com/qooqapp/qooq/pkg/client"
)

// sshHostKeyPolicy decides how SSH clones verify the remote host key. A
// headless watcher has no interactive known_hosts, so without an explicit
// policy the first clone of any real host fails with "knownhosts: key is
// unknown". The three states are mutually ordered by callback():
//   - Insecure: skip verification entirely (dev/test only; logs a warning).
//   - KnownHostsPath set: verify against that known_hosts file.
//   - both zero: return a nil callback, leaving go-git's strict default
//     (its own known_hosts DB) in force.
type sshHostKeyPolicy struct {
	KnownHostsPath string
	Insecure       bool
}

// callback resolves the policy into a crypto/ssh HostKeyCallback. A nil
// callback (with nil error) means "let go-git apply its default".
func (p sshHostKeyPolicy) callback() (cryptossh.HostKeyCallback, error) {
	if p.Insecure {
		return cryptossh.InsecureIgnoreHostKey(), nil
	}
	if p.KnownHostsPath != "" {
		return ssh.NewKnownHostsCallback(p.KnownHostsPath)
	}
	return nil, nil
}

// sshUserFromURL extracts the SSH login user from a git remote URL, defaulting
// to "git" (GitHub/GitLab convention) when the URL carries no user or cannot be
// parsed. Self-hosted servers that use a different account (e.g. "gitea") are
// honored via scp-style URLs like "gitea@host:org/repo.git".
func sshUserFromURL(raw string) string {
	ep, err := transport.NewEndpoint(raw)
	if err != nil || ep.User == "" {
		return "git"
	}
	return ep.User
}

// appAuthFunc fetches a clone credential for a namespace from somewhere this
// package does not know about — the external manager, in practice. nil means this
// watcher has none, which is every offline install.
type appAuthFunc func(namespace, repoURL string) (username, password string, err error)

// gitAuth is everything the git helpers need to authenticate.
//
// A struct rather than a growing parameter list: the four call sites pass
// w.gitAuth() and adding a third kind of credential does not touch them.
type gitAuth struct {
	hostKey sshHostKeyPolicy
	// appToken is nil unless a external manager is configured.
	appToken appAuthFunc
	// fetchTimeout bounds one clone or ls-remote (git.clone_timeout); zero
	// means defaultCloneTimeout.
	fetchTimeout time.Duration
	// maxCloneBytes caps what one fetch of a tenant's repository may
	// download (git.max_clone_bytes, dialguard.go) and what its checkout may
	// write (checkoutWithinLimit); zero means
	// defaultMaxCloneBytes. The operator's own repositories are not capped.
	maxCloneBytes int64
	// parent is the watcher's lifetime; nil (tests, one-off callers) means
	// a fetch is bounded by its timeout alone.
	parent context.Context
}

// maxCheckoutFiles is the most files a tenant checkout may create. A var so a
// test need not commit fifty thousand files.
var maxCheckoutFiles = maxUploadEntries

const (
	defaultCloneTimeout  = 10 * time.Minute
	defaultMaxCloneBytes = 1 << 30 // 1 GiB
)

// fetchContext is the context one clone or ls-remote of t runs under: the
// timeout, and for a tenant the byte budget the guarded transport enforces.
// Without the timeout a remote that accepts the connection and then sends
// nothing held a sweep worker (and the target's lock) forever.
func (ga gitAuth) fetchContext(t *Target) (context.Context, context.CancelFunc) {
	timeout := ga.fetchTimeout
	if timeout <= 0 {
		timeout = defaultCloneTimeout
	}
	parent := ga.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	if isTenantSource(t) {
		ctx = withCloneBudget(ctx, ga.cloneLimit())
	}
	return ctx, cancel
}

// fetchErr says which limit a fetch ran into, when it was a limit: go-git
// reports a deadline as a bare "context deadline exceeded".
func (ga gitAuth) fetchErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	// Asked of the budget, not of err: go-git does not always wrap the
	// reader's error.
	if b, ok := ctx.Value(cloneBudgetKey{}).(*cloneBudget); ok && b.used.Load() > b.limit {
		return errCloneTooLarge{limit: b.limit}
	}
	// The watcher stopping is not the repository's fault: not counted toward
	// giving up, and said as what it is.
	if ga.parent != nil && ga.parent.Err() != nil {
		return notTheRepository(fmt.Errorf("%w (the watcher is stopping)", err))
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		timeout := ga.fetchTimeout
		if timeout <= 0 {
			timeout = defaultCloneTimeout
		}
		return fmt.Errorf("%w (gave up after %s, git.clone_timeout)", err, timeout)
	}
	return err
}

// authMethodFor builds the go-git transport.AuthMethod for a target based on
// its AuthType. "none" returns (nil, nil): unauthenticated access.
func authMethodFor(t *Target, ga gitAuth) (transport.AuthMethod, error) {
	hk := ga.hostKey
	switch t.AuthType {
	case "", AuthTypeNone:
		return nil, nil
	case AuthTypeGitHubApp:
		// Nothing is stored on the target for this: no token, not even the
		// installation id. It is fetched per use
		// and expires by itself, so a target row is never a credential.
		if ga.appToken == nil {
			return nil, errNoControlPlane
		}
		// A namespace that names no account can never be authorised, and the
		// watcher can say so without a round trip. Note namespaceOf normalises
		// an absent namespace to "default" — the offline default, which belongs
		// to nobody — so checking for the empty string alone would send a
		// request that is certain to be refused, and the operator would get the
		// external manager's "bad request" instead of being told what is actually
		// wrong with the target.
		//
		// Whether any other namespace really belongs to the asking account is
		// not knowable here, and deliberately so: that is the external manager's
		// decision, and duplicating it would put a second opinion about
		// ownership on the node.
		ns := namespaceOf(t)
		if ns == "" || ns == client.DefaultNamespace {
			return nil, fmt.Errorf(
				"auth_type=%s needs a namespace that names an account, and this target's is %q",
				AuthTypeGitHubApp, ns)
		}
		user, pass, err := ga.appToken(ns, t.RepoURL)
		if err != nil {
			if isAuthRefused(err) {
				// The external manager answered "no" (not installed, not
				// selected, another account's...). The repository may be
				// public, so the caller tries without credentials and only
				// reports this if that fails too — see withAppFallback.
				return nil, &appRefusal{err: err}
			}
			return nil, err
		}
		return &githttp.BasicAuth{Username: user, Password: pass}, nil
	case AuthTypeToken:
		if t.AuthCredential == "" {
			return nil, errors.New("auth_type=token but auth_credential is empty")
		}
		// "git" is the conventional username GitHub expects for token auth
		// over HTTPS; GitLab (and most other hosts) accept any non-empty
		// username alongside the token as the password.
		return &githttp.BasicAuth{Username: "git", Password: t.AuthCredential}, nil
	case AuthTypeBasic:
		if t.AuthCredential == "" {
			return nil, errors.New("auth_type=basic but auth_credential is empty")
		}
		// The same user and password go-git took from a URL's userinfo,
		// which is where this credential usually came from (repocreds.go).
		user, pass := basicCredential(t.AuthCredential)
		return &githttp.BasicAuth{Username: user, Password: pass}, nil
	case AuthTypeSSHKey:
		if t.AuthCredential == "" {
			return nil, errors.New("auth_type=ssh-key but auth_credential (PEM) is empty")
		}
		cb, err := hk.callback()
		if err != nil {
			return nil, fmt.Errorf("ssh host key policy: %w", err)
		}
		pk, err := ssh.NewPublicKeys(sshUserFromURL(t.RepoURL), []byte(t.AuthCredential), "")
		if err != nil {
			return nil, err
		}
		if cb != nil {
			pk.HostKeyCallback = cb
		}
		return pk, nil
	default:
		return nil, fmt.Errorf("unknown auth_type %q", t.AuthType)
	}
}

// appRefusal is the external manager declining to give a GitHub App credential.
//
// Every github.com project on a shared node is created with App auth, including public
// ones nobody installed the App for, so a refusal is not yet a failure: the
// repository is tried anonymously. If that fails as well, the refusal is the
// error reported — it says which of "not installed", "this repository is not
// selected", "connected to another account" or "suspended" it is and what to
// do, where git would only say "Repository not found".
type appRefusal struct{ err error }

func (e *appRefusal) Error() string { return e.err.Error() }
func (e *appRefusal) Unwrap() error { return e.err }

// withAppFallback runs op with the target's credentials, or without any when
// the external manager refused App access, and decides which error to report.
func withAppFallback(t *Target, ga gitAuth, op func(transport.AuthMethod) error) error {
	auth, err := authMethodFor(t, ga)
	var refused *appRefusal
	if errors.As(err, &refused) {
		auth = nil
	} else if err != nil {
		return err
	}
	opErr := op(auth)
	if opErr != nil && refused != nil {
		return fmt.Errorf("GitHub App access: %w (without it: %v)", refused.err, opErr)
	}
	return opErr
}

// ResolveRemoteHead returns the commit hash that branch currently points to
// on the remote, without cloning (equivalent to `git ls-remote`).
func ResolveRemoteHead(t *Target, ga gitAuth) (string, error) {
	repoURL, err := repoURLFor(t)
	if err != nil {
		return "", err
	}
	remote := git.NewRemote(nil, &config.RemoteConfig{
		Name: "origin",
		URLs: []string{repoURL},
	})

	ctx, cancel := ga.fetchContext(t)
	defer cancel()
	var refs []*plumbing.Reference
	err = withAppFallback(t, ga, func(auth transport.AuthMethod) error {
		var err error
		refs, err = remote.ListContext(ctx, &git.ListOptions{Auth: auth})
		if err != nil {
			return fmt.Errorf("list remote refs: %w", ga.fetchErr(ctx, err))
		}
		return nil
	})
	if err != nil {
		return "", err
	}

	branchRef := plumbing.NewBranchReferenceName(t.Branch)
	for _, ref := range refs {
		if ref.Name() == branchRef {
			return ref.Hash().String(), nil
		}
	}
	return "", fmt.Errorf("branch %q not found on remote %s", t.Branch, t.RepoURL)
}

// cloneBranch does a shallow (depth 1), single-branch clone of t's repo/branch
// into destDir (which must already exist and be empty), returning the resolved
// HEAD commit hash.
func cloneBranch(t *Target, destDir string, ga gitAuth) (string, error) {
	c, err := cloneBranchCommit(t, destDir, ga)
	return c.hash, err
}

// clonedCommit is the commit a clone landed on. message and author are for
// the deploy history and best-effort: empty when the commit object could not
// be read.
type clonedCommit struct {
	hash    string
	message string
	author  string
}

// cloneBranchCommit is cloneBranch, also reporting the HEAD commit's message
// and author name.
func cloneBranchCommit(t *Target, destDir string, ga gitAuth) (clonedCommit, error) {
	repoURL, err := repoURLFor(t)
	if err != nil {
		return clonedCommit{}, err
	}
	ctx, cancel := ga.fetchContext(t)
	defer cancel()
	// A tenant's download is capped by the guarded transport, but a packfile
	// compresses: a few MB of zeros check out as gigabytes. So a tenant's
	// clone stops before the checkout, the tree is measured, and only a tree
	// under the same cap is written to disk.
	tenant := isTenantSource(t)
	var repo *git.Repository
	err = withAppFallback(t, ga, func(auth transport.AuthMethod) error {
		var err error
		repo, err = git.PlainCloneContext(ctx, destDir, false, &git.CloneOptions{
			URL:           repoURL,
			Auth:          auth,
			ReferenceName: plumbing.NewBranchReferenceName(t.Branch),
			SingleBranch:  true,
			Depth:         1,
			NoCheckout:    tenant,
		})
		if err != nil {
			return fmt.Errorf("clone: %w", ga.fetchErr(ctx, err))
		}
		return nil
	})
	if err != nil {
		return clonedCommit{}, err
	}

	head, err := repo.Head()
	if err != nil {
		return clonedCommit{}, fmt.Errorf("resolve HEAD after clone: %w", err)
	}
	if tenant {
		if err := checkoutWithinLimit(repo, head.Hash(), ga.cloneLimit()); err != nil {
			return clonedCommit{}, err
		}
	}
	out := clonedCommit{hash: head.Hash().String()}
	if c, err := repo.CommitObject(head.Hash()); err == nil {
		// Both come from the repository: untrusted, and shown to people.
		out.message = truncateRunes(sanitizeText(c.Message, true), commitMessageMax)
		out.author = truncateRunes(sanitizeText(c.Author.Name, false), actorMax)
	}
	return out, nil
}

// cloneLimit is git.max_clone_bytes with its default applied.
func (ga gitAuth) cloneLimit() int64 {
	if ga.maxCloneBytes <= 0 {
		return defaultMaxCloneBytes
	}
	return ga.maxCloneBytes
}

// checkoutWithinLimit writes commit's tree into a clone made with NoCheckout,
// after adding up what that would write: every file's size as the object
// store records it (a blob stored whole in the pack is not inflated for
// this; one stored as a delta is resolved in memory), counted once per path
// because that is what a checkout writes. Over limit, nothing is written and the error names
// git.max_clone_bytes. Submodules are not in the sum and not checked out,
// as before (the clone never fetched them). More than maxCheckoutFiles files
// is refused the same way.
func checkoutWithinLimit(repo *git.Repository, commit plumbing.Hash, limit int64) error {
	c, err := repo.CommitObject(commit)
	if err != nil {
		return fmt.Errorf("read HEAD commit after clone: %w", err)
	}
	tree, err := c.Tree()
	if err != nil {
		return fmt.Errorf("read HEAD tree after clone: %w", err)
	}
	var total int64
	files := 0
	stop := errors.New("over the limit")
	tooMany := errors.New("too many files")
	err = tree.Files().ForEach(func(f *object.File) error {
		total += f.Size
		if total > limit {
			return stop
		}
		// Bytes alone miss a tree of a million empty files: one blob in the
		// pack, a million inodes on the node's disk. The same cap as an
		// upload's entries (untar.go).
		if files++; files > maxCheckoutFiles {
			return tooMany
		}
		return nil
	})
	if errors.Is(err, stop) {
		return errCheckoutTooLarge{limit: limit}
	}
	if errors.Is(err, tooMany) {
		return errCheckoutTooManyFiles{limit: maxCheckoutFiles}
	}
	if err != nil {
		return fmt.Errorf("measure HEAD tree after clone: %w", err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return fmt.Errorf("checkout: %w", err)
	}
	if err := wt.Checkout(&git.CheckoutOptions{Hash: commit, Force: true}); err != nil {
		return fmt.Errorf("checkout: %w", err)
	}
	return nil
}

// mkTempCloneDir creates a fresh temp directory for a pipeline run's clone.
func mkTempCloneDir(name string) (string, error) {
	return os.MkdirTemp("", "qooq-watcher-"+name+"-")
}
