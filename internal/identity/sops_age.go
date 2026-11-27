package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"

	"github.com/TimCares/go-see"
	"go.uber.org/zap"
	"go.yaml.in/yaml/v3"

	"github.com/TimCares/go-dockerctl/internal/identity/sops"
	"github.com/TimCares/go-dockerctl/internal/utils"
)

// SOPSKeySources are the kinds of key SOPS can encrypt secrets for.
type SOPSKeySources string

const (
	// Age is an age X25519 key.
	Age SOPSKeySources = "age"
	// PGP is a PGP / GnuPG key.
	PGP SOPSKeySources = "pgp"
	// KMS is any Key Management System, e.g. HashiCorp Vault.
	KMS SOPSKeySources = "kms"
)

// addAgeRecipientToSOPSConfig adds recipient to the creation rules with the given path regexes.
//
// Missing rules, and a missing config file, are created. New rules come first,
// because SOPS uses the first matching rule and they are more specific than a user's catch-all rule.
func addAgeRecipientToSOPSConfig(ctx context.Context, configPath string, creationRules []string, recipient string) error {
	ctx = see.With(ctx, zap.String("sopsConfigPath", configPath))

	var sopsConfig sops.Config

	rawConfig, err := os.ReadFile(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		see.L(ctx).Info("Creating sops config file")
	case err != nil:
		return fmt.Errorf("reading sops config file: %w", err)
	default:
		if err := yaml.Unmarshal(rawConfig, &sopsConfig); err != nil {
			return fmt.Errorf("decoding sops config file: %w", err)
		}
	}

	writeRequired := false
	var newRules []sops.CreationRule

	for _, pathRegex := range creationRules {
		i := slices.IndexFunc(sopsConfig.CreationRules, func(rule sops.CreationRule) bool {
			return rule.PathRegex == pathRegex
		})
		if i == -1 {
			newRules = append(newRules, sops.CreationRule{PathRegex: pathRegex, Age: []string{recipient}})
			see.L(ctx).Info("Added creation rule with recipient", zap.String("creationRule", pathRegex))
			writeRequired = true
			continue
		}

		creationRule := &sopsConfig.CreationRules[i]
		if slices.Contains(creationRule.Age, recipient) {
			see.L(ctx).Info("Creation rule already has recipient", zap.String("creationRule", pathRegex))
			continue
		}
		creationRule.Age = append(creationRule.Age, recipient)
		see.L(ctx).Info("Added recipient to creation rule", zap.String("creationRule", pathRegex))
		writeRequired = true
	}

	if !writeRequired {
		return nil
	}
	sopsConfig.CreationRules = append(newRules, sopsConfig.CreationRules...)

	updatedConfig, err := yaml.Marshal(&sopsConfig)
	if err != nil {
		return fmt.Errorf("encoding sops config file: %w", err)
	}

	if err := utils.AtomicWrite(configPath, updatedConfig, utils.UserFilePerm); err != nil {
		return fmt.Errorf("writing sops config file: %w", err)
	}

	return nil
}

// SOPSConfigCreationRule is the path regex of the creation rule for every SOPS file named fileName.
//
// SOPS matches it against the path relative to the SOPS config,
// so it matches the file name in any dir, but no file merely ending with it.
func SOPSConfigCreationRule(fileName string) string {
	return `(^|[/\\])` + regexp.QuoteMeta(fileName) + `$`
}
