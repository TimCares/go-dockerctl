package sops

import (
	"context"

	"github.com/getsops/sops/v3/age"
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
	return updatekeys.UpdateKeys(opts)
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
	if err != nil {
		return s.Server.Decrypt(ctx, req)
	}
	return &keyservice.DecryptResponse{Plaintext: plaintext}, nil
}
