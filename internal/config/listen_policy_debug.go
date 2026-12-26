//go:build !hardened

package config

// hardenedBuild reports which build this is.
const hardenedBuild = false

// hardenedListenPolicy is a no-op in inspect builds: the existing
// allow_plaintext escape hatch in ValidateListenPolicy applies unchanged.
func hardenedListenPolicy(_ *Config, _ listenPolicy) error { return nil }
