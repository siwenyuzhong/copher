//go:build !darwin

package secret

// There is no portable keychain to talk to: Linux wants a secret service daemon that
// may not be running, and Windows wants DPAPI with a prompt of its own. The key is a
// 0600 file in the state directory here, which is not a downgrade to report — it is
// how this platform stores a secret.
func keychainGet(string) (string, bool, error) { return "", false, errUnsupported }

func keychainPut(string, string) error { return errUnsupported }
