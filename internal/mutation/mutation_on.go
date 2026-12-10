//go:build mutation

package mutation

import "os"

// On reports whether EVAL_MUTATION names this deliberate break. Only in a -tags mutation build.
func On(name string) bool { return os.Getenv("EVAL_MUTATION") == name }
