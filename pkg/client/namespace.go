package client

// DefaultNamespace is the namespace a component lands in when none is given.
// Unlike the empty string it replaced, it is a real stored value: every
// component has a namespace, and `namespace: default` and an omitted namespace
// are the same namespace rather than two spellings of "none".
//
// This lives in the wire package because the daemon, the watcher and the CLI
// all have to agree on it exactly. Any of them treating "" and "default" as
// different would split one component into two that share a displayed name.
const DefaultNamespace = "default"

// NormalizeNamespace fills in the default. Every path that accepts a namespace
// from outside calls it, and so does every path that reads one that may have
// been stored before the default existed — which is why it is written to be
// safe to apply twice.
func NormalizeNamespace(ns string) string {
	if ns == "" {
		return DefaultNamespace
	}
	return ns
}

// DefaultAppNetwork is the per-app network a component gets when nothing named
// one: "qooq-<component>" in the default namespace (the name single-namespace
// installs have always used), "qooq-<namespace>-<component>" elsewhere.
//
// It lives beside NormalizeNamespace for the same reason: the watcher assigns
// it to apps it deploys, and qooqd assigns it to a tenant component that
// arrives without a network. The two must land on the same name, or one app
// ends up split across two networks.
func DefaultAppNetwork(namespace, component string) string {
	ns := NormalizeNamespace(namespace)
	if ns == DefaultNamespace {
		return "qooq-" + component
	}
	return "qooq-" + ns + "-" + component
}
