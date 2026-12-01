package sops

import (
	"context"
	"errors"
	"io"
	"log"
	"os"

	"github.com/fatih/color"
	"github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/cmd/sops/codes"
	"github.com/getsops/sops/v3/cmd/sops/subcommand/updatekeys"
	"github.com/getsops/sops/v3/keyservice"
)

// UpdateKeys updates the recipients of sopsFilePath to its creation rule.
//
// Decrypting the data key tries identities first, then the identities SOPS finds itself,
// e.g. through SOPS_AGE_KEY_FILE.
func UpdateKeys(sopsConfigFilePath string, sopsFilePath string, identities age.ParsedIdentities) error {
	opts := updatekeys.Opts{
		InputPath:       sopsFilePath,
		ShamirThreshold: 0, // 0 -> SOPS default value, means to keep the file's current one. TODO: maybe later surface in API.
		KeyServices:     []keyservice.KeyServiceClient{keyservice.NewCustomLocalClient(ageKeyServer{identities: identities})},
		Interactive:     false, // Always automatic.
		ConfigPath:      sopsConfigFilePath,
		InputType:       "yaml", // Opinionated: We only support yaml.
	}
	// updatekeys prints "Syncing keys..." through the standard logger and the key diff
	// to stdout, including via fatih/color, and has no quiet option.
	return withoutSOPSOutput(func() error { return updatekeys.UpdateKeys(opts) })
}

// withoutSOPSOutput discards what SOPS writes while fn runs, then restores the writers.
func withoutSOPSOutput(fn func() error) error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return fn()
	}
	defer null.Close()

	stdout := os.Stdout
	colorOutput := color.Output
	logger := log.Writer()
	os.Stdout = null
	color.Output = null
	log.SetOutput(io.Discard)
	defer func() {
		os.Stdout = stdout
		color.Output = colorOutput
		log.SetOutput(logger)
	}()
	return fn()
}

// IsNoKeyError reports whether err is [UpdateKeys] failing because no available key decrypts the file.
func IsNoKeyError(err error) bool {
	var exitErr interface{ ExitCode() int }
	return errors.As(err, &exitErr) && exitErr.ExitCode() == codes.CouldNotRetrieveKey
}

// ageKeyServer is the default local key service, but decrypts age keys with identities.
//
// SOPS itself only loads age identities from env vars and its own default key file,
// while dockerctl keeps one key file per project and env.
type ageKeyServer struct {
	keyservice.Server
	identities age.ParsedIdentities
}

func (s ageKeyServer) Decrypt(ctx context.Context, req *keyservice.DecryptRequest) (*keyservice.DecryptResponse, error) {
	ageKey := req.GetKey().GetAgeKey()
	if ageKey == nil || len(s.identities) == 0 {
		return s.Server.Decrypt(ctx, req)
	}

	masterKey := age.MasterKey{Recipient: ageKey.Recipient, EncryptedKey: string(req.GetCiphertext())}
	s.identities.ApplyToMasterKey(&masterKey)
	plaintext, err := masterKey.Decrypt()
	if err == nil {
		return &keyservice.DecryptResponse{Plaintext: plaintext}, nil
	}
	resp, fallbackErr := s.Server.Decrypt(ctx, req)
	if fallbackErr != nil {
		return nil, err // The fallback error only lists where SOPS looked for keys, while identities were the keys actually tried.
	}
	return resp, nil
}
