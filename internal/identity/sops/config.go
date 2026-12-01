package sops

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/TimCares/go-see"
	"go.uber.org/zap"
	"go.yaml.in/yaml/v3"

	"github.com/TimCares/go-dockerctl/internal/utils"
)

const keyGroupsField = "key_groups"

// keyList is a list of keys, which SOPS also accepts as a comma-separated string.
type keyList []string

func (s *keyList) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		*s = nil
		for key := range strings.SplitSeq(node.Value, ",") {
			if key = strings.TrimSpace(key); key != "" {
				*s = append(*s, key)
			}
		}
		return nil

	case yaml.SequenceNode:
		var values []string
		if err := node.Decode(&values); err != nil {
			return err
		}
		*s = values
		return nil

	default:
		return errors.New("expected string or list of strings")
	}
}

// CreationRule is a creation rule of a SOPS config.
// Fields dockerctl doesn't manage (e.g. shamir_threshold) are kept in Extra, so unknown keys are intentional here.
type CreationRule struct {
	PathRegex     string  `yaml:"path_regex"`
	KMS           keyList `yaml:"kms,omitempty"`
	Age           keyList `yaml:"age,omitempty"`
	PGP           keyList `yaml:"pgp,omitempty"`
	GCPKMS        keyList `yaml:"gcp_kms,omitempty"`
	HCKMS         keyList `yaml:"hckms,omitempty"`
	AzureKeyVault keyList `yaml:"azure_keyvault,omitempty"`
	VaultURI      keyList `yaml:"hc_vault_transit_uri,omitempty"`

	Extra map[string]any `yaml:",inline"`
}

// keyLists are all fields of the rule listing keys.
func (r *CreationRule) keyLists() []*keyList {
	return []*keyList{&r.KMS, &r.Age, &r.PGP, &r.GCPKMS, &r.HCKMS, &r.AzureKeyVault, &r.VaultURI}
}

// Config is a SOPS config file. Fields dockerctl doesn't manage are kept in Extra.
type Config struct {
	CreationRules []CreationRule `yaml:"creation_rules"`

	Extra map[string]any `yaml:",inline"`
}

// DerivedRule is a creation rule whose keys are the union of the keys of its Sources.
type DerivedRule struct {
	PathRegex string
	// Sources are the path regexes of the rules to take the keys from.
	Sources []string
}

// FileNameRule is the path regex of the creation rule for every SOPS file named fileName.
//
// SOPS matches it against the path relative to the SOPS config,
// so it matches the file name in any dir, but no file merely ending with it.
func FileNameRule(fileName string) string {
	return `(^|[/\\])` + regexp.QuoteMeta(fileName) + `$`
}

// FilePathRule is the path regex of the creation rule for exactly the SOPS file at relPath,
// relative to the SOPS config.
func FilePathRule(relPath string) string {
	parts := strings.Split(filepath.ToSlash(relPath), "/")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return "^" + strings.Join(parts, `[/\\]`) + "$"
}

// UpdateConfig adds ageRecipient to the creation rules with recipientRules as path regex,
// then sets the keys of derivedRules from their sources.
//
// Missing rules, and a missing config file, are created. New rules come first,
// because SOPS uses the first matching rule and they are more specific than a user's catch-all rule.
// The file is rewritten without its comments.
func UpdateConfig(ctx context.Context, configPath string, recipientRules []string, ageRecipient string, derivedRules []DerivedRule) error {
	ctx = see.With(ctx, zap.String("sopsConfigPath", configPath))

	var cfg Config
	rawConfig, err := os.ReadFile(configPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		see.L(ctx).Info("Creating sops config file")
	case err != nil:
		return fmt.Errorf("reading sops config file: %w", err)
	default:
		if err := yaml.Unmarshal(rawConfig, &cfg); err != nil {
			return fmt.Errorf("decoding sops config file: %w", err)
		}
	}

	rules := ruleSet{rules: cfg.CreationRules}
	for _, pathRegex := range recipientRules {
		rules.addRecipient(ctx, pathRegex, ageRecipient)
	}
	for _, derived := range derivedRules {
		if err := rules.derive(ctx, derived); err != nil {
			return fmt.Errorf("creation rule %s: %w", derived.PathRegex, err)
		}
	}

	if !rules.changed {
		return nil
	}
	cfg.CreationRules = rules.rules

	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(&cfg); err != nil {
		return fmt.Errorf("encoding sops config file: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("encoding sops config file: %w", err)
	}

	if err := utils.AtomicWrite(configPath, buf.Bytes(), utils.UserFilePerm); err != nil {
		return fmt.Errorf("writing sops config file: %w", err)
	}
	return nil
}

// ruleSet is the creation rules of a SOPS config being edited.
type ruleSet struct {
	rules []CreationRule
	// added is the number of rules added in front of rules.
	added   int
	changed bool
}

func (s *ruleSet) find(pathRegex string) int {
	return slices.IndexFunc(s.rules, func(rule CreationRule) bool { return rule.PathRegex == pathRegex })
}

func (s *ruleSet) findOrAdd(pathRegex string) int {
	if i := s.find(pathRegex); i != -1 {
		return i
	}
	s.rules = slices.Insert(s.rules, s.added, CreationRule{PathRegex: pathRegex})
	s.added++
	s.changed = true
	return s.added - 1
}

func (s *ruleSet) addRecipient(ctx context.Context, pathRegex, recipient string) {
	ctx = see.With(ctx, zap.String("creationRule", pathRegex))

	rule := &s.rules[s.findOrAdd(pathRegex)]
	if slices.Contains(rule.Age, recipient) {
		see.L(ctx).Info("Creation rule already has recipient")
		return
	}
	rule.Age = append(rule.Age, recipient)
	s.changed = true
	see.L(ctx).Info("Added recipient to creation rule")
}

func (s *ruleSet) derive(ctx context.Context, derived DerivedRule) error {
	var keys CreationRule
	hasKeys := false
	for _, source := range derived.Sources {
		i := s.find(source)
		if i == -1 {
			continue // No keys for this source yet.
		}
		sourceRule := &s.rules[i]
		if _, ok := sourceRule.Extra[keyGroupsField]; ok {
			return fmt.Errorf("source rule %s uses %s, which cannot be merged", source, keyGroupsField)
		}
		for j, sourceKeys := range sourceRule.keyLists() {
			derivedKeys := keys.keyLists()[j]
			for _, key := range *sourceKeys {
				if !slices.Contains(*derivedKeys, key) {
					*derivedKeys = append(*derivedKeys, key)
					hasKeys = true
				}
			}
		}
	}

	i := s.find(derived.PathRegex)
	if i == -1 && !hasKeys {
		return nil // SOPS rejects rules without keys.
	}
	if i == -1 {
		i = s.findOrAdd(derived.PathRegex)
	}

	rule := &s.rules[i]
	changed := false
	for j, current := range rule.keyLists() {
		if want := *keys.keyLists()[j]; !slices.Equal(*current, want) {
			*current = want
			changed = true
		}
	}
	if changed {
		s.changed = true
		see.L(ctx).Info("Updated derived creation rule", zap.String("creationRule", derived.PathRegex))
	}
	return nil
}
