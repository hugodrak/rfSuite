package config

import "sync"

// Secrets (API tokens, decryption keys) are never sent back to the
// browser. GET /api/config returns Redacted(cfg): every non-empty secret
// is replaced by RedactedToken. The UI PUTs the whole config back, so
// PUT /api/config calls RestoreSecrets(stored, &next) first: a secret that
// comes back as RedactedToken keeps its stored value; any other value
// (including "") replaces it.
//
// A secret field is registered once with RegisterSecret. Its accessor
// returns pointers to the secret strings of a config; for secrets inside
// slices (e.g. per-device keys) it must return them in a stable order so
// that the stored and incoming configs pair up by position, and Redacted
// copies such slices before masking them (see CloneSecretSlices).

// RedactedToken replaces a stored secret in GET /api/config responses.
const RedactedToken = "********"

// SecretField describes one kind of secret in Config.
type SecretField struct {
	Name string
	// Fields returns pointers to the secret strings of c.
	Fields func(c *Config) []*string
	// Clone, if set, deep-copies any slices of c that hold secrets so
	// Redacted can mask them without touching the stored config.
	Clone func(c *Config)
	// Restore, if set, replaces the positional pairing of RestoreSecrets
	// for this field (e.g. per-meter keys pair up by meter ID, so removing
	// or reordering rows can never move a key to another meter).
	Restore func(stored Config, next *Config)
}

var (
	secretsMu sync.RWMutex
	secrets   []SecretField
)

// RegisterSecret adds a secret field (call from init or before serving).
func RegisterSecret(f SecretField) {
	secretsMu.Lock()
	defer secretsMu.Unlock()
	secrets = append(secrets, f)
}

func init() {
	RegisterSecret(SecretField{Name: "cell.opencellid_token", Fields: func(c *Config) []*string {
		return []*string{&c.Cell.OpenCellIDToken}
	}})
}

// Redacted returns a copy of c with every non-empty secret replaced by
// RedactedToken.
func Redacted(c Config) Config {
	secretsMu.RLock()
	defer secretsMu.RUnlock()
	for _, s := range secrets {
		if s.Clone != nil {
			s.Clone(&c)
		}
		for _, p := range s.Fields(&c) {
			if *p != "" {
				*p = RedactedToken
			}
		}
	}
	return c
}

// RestoreSecrets replaces secrets in next that equal RedactedToken with
// the stored value at the same position (or "" if there is none).
func RestoreSecrets(stored Config, next *Config) {
	secretsMu.RLock()
	defer secretsMu.RUnlock()
	for _, s := range secrets {
		if s.Restore != nil {
			s.Restore(stored, next)
			continue
		}
		old := s.Fields(&stored)
		for i, p := range s.Fields(next) {
			if *p != RedactedToken {
				continue
			}
			*p = ""
			if i < len(old) {
				*p = *old[i]
			}
		}
	}
}
