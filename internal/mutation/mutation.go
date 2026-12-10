//go:build !mutation

// Package mutation holds the eval's deliberate breaks. In a normal build On is always false and
// the compiler drops every branch behind it; only a build with -tags mutation can switch one on
// (with EVAL_MUTATION), to prove the eval notices.
package mutation

// On reports whether a deliberate break is switched on. Never, in this build.
func On(string) bool { return false }
