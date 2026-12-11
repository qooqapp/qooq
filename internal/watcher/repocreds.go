package watcher

import (
	"errors"
	"net/url"
	"strings"
)

// Credentials written into an https repo_url (https://user:token@host/x.git)
// used to be stored as typed: in plaintext in the database, next to an
// auth_credential column that is encrypted, and echoed back by every GET.
//
// A new target or stack now has them taken out of the URL and stored as an
// auth_type=basic credential (encrypted like any other); the URL kept is the
// clean one. Rows written before this keep their URL — there is no migration
// — and every API response shows it with the userinfo masked
// (redactRepoURL), as logs and errors already did (maskRepoCredentials).

// errRepoURLCredentialsTwice is a create request that carries credentials both
// in repo_url and in auth_credential: which one should win is a guess, and a
// wrong guess clones with the credential the operator meant to replace.
var errRepoURLCredentialsTwice = errors.New(
	"repo_url carries credentials (user:password@) and auth_credential is also set: give them in one place " +
		"(remove them from repo_url, or leave auth_credential and auth_type empty)")

// splitRepoURLCredentials takes the userinfo out of an http(s) repo URL. It
// returns the URL without it and the credential in auth_type=basic's format:
// the percent-decoded "user:password" (no colon when the URL had a user
// only), which is what go-git built its basic auth from when the URL carried
// it. ok is false for a URL with no userinfo, or one that is not http(s):
// the user in ssh://git@host or git@host:x is the ssh login, not a secret.
//
// Userinfo with neither a user nor a password (https://@host/x,
// https://:@host/x) carries no credential: the URL comes back without it and
// ok is false, so it does not become an auth_type=basic with an empty user
// and password — which go-git would then send as an Authorization header.
func splitRepoURLCredentials(raw string) (clean, credential string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User == nil {
		return raw, "", false
	}
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		return raw, "", false
	}
	credential = u.User.Username()
	pass, has := u.User.Password()
	if has {
		credential += ":" + pass
	}
	u.User = nil
	if credential == "" || credential == ":" {
		return u.String(), "", false
	}
	return u.String(), credential, true
}

// basicCredential splits an auth_type=basic credential back into the user and
// password: at the first colon, since a basic-auth user cannot contain one
// (RFC 7617).
func basicCredential(cred string) (user, pass string) {
	user, pass, _ = strings.Cut(cred, ":")
	return user, pass
}

// moveRepoURLCredentials applies the rule above to a create request: the
// credentials in an http(s) repoURL move to auth_type=basic, unless
// auth_credential or another auth_type was given too (errRepoURLCredentialsTwice).
func moveRepoURLCredentials(repoURL, authType, authCredential string) (string, string, string, error) {
	clean, cred, ok := splitRepoURLCredentials(repoURL)
	if !ok {
		return clean, authType, authCredential, nil
	}
	if authCredential != "" || (authType != "" && authType != AuthTypeNone && authType != AuthTypeBasic) {
		return "", "", "", errRepoURLCredentialsTwice
	}
	return clean, AuthTypeBasic, cred, nil
}

// redactRepoURL is raw for display: an http(s) URL's userinfo, and any other
// URL's password, replaced by "***". Not a URL (scp-style git@host:x) or no
// userinfo: unchanged.
func redactRepoURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	_, hasPass := u.User.Password()
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" && !hasPass {
		return raw
	}
	keep := ""
	if s := strings.ToLower(u.Scheme); s != "http" && s != "https" {
		keep = u.User.Username() // the ssh login stays readable
	}
	u.User = nil
	out := u.String()
	prefix := u.Scheme + "://"
	if !strings.HasPrefix(out, prefix) {
		return maskRepoCredentials(raw, raw)
	}
	masked := "***"
	if keep != "" {
		masked = url.User(keep).String() + ":***"
	}
	return prefix + masked + "@" + strings.TrimPrefix(out, prefix)
}
