package core

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/TimCares/go-see"

	"github.com/TimCares/go-dockerctl/internal/appdirs"
	"github.com/TimCares/go-dockerctl/internal/config"
	"github.com/TimCares/go-dockerctl/internal/identity"
	internalSOPS "github.com/TimCares/go-dockerctl/internal/identity/sops"
	"github.com/TimCares/go-dockerctl/internal/observability"
	"github.com/TimCares/go-dockerctl/internal/observability/events"
	"github.com/TimCares/go-dockerctl/internal/project"
	"github.com/TimCares/go-dockerctl/internal/utils"
)

type MaybeCreateNewAgeHostIdentitiesArgs struct {
	ProjectMetadata *project.ProjectMetadata
	Envs            []string
}

func MaybeCreateNewAgeHostIdentities(ctx context.Context, args MaybeCreateNewAgeHostIdentitiesArgs) ([]string, error) {
	recipients := make([]string, 0, len(args.Envs))

	err := observability.ForEachEnv(ctx, args.Envs, func(ctx context.Context, env string) error {
		identityPath, err := getAgeIdentityPath(args.ProjectMetadata, env)
		if err != nil {
			return err
		}

		// TODO: should we somehow support multi-file atomic writes? Currently, we only have per-file atomic writes.
		recipient, err := identity.MaybeCreateNewAgeIdentity(ctx, identityPath)
		if err != nil {
			return err
		}
		recipients = append(recipients, recipient)
		// Note: We do NOT emit some "IdentityCreated" event here.
		// Creating an identity is scoped to a project and env,
		// but it doesn't change project state until the key is added as a recipient,
		// so no event is emitted here.
		return nil
	})
	if err != nil {
		return nil, err
	}

	return recipients, nil
}

// getAgeIdentityPath returns the path of the age key file SOPS should use.
func getAgeIdentityPath(projectMetadata *project.ProjectMetadata, env string) (string, error) {
	envDir, err := appdirs.ProjectEnvDir(projectMetadata.Id, env)
	if err != nil {
		return "", fmt.Errorf("determining project env dir: %w", err)
	}
	return identity.AgeKeyFile(envDir), nil
}

// localAgeKeyFiles returns the key files this host has for any of envs.
// A defaults file can be decrypted with the key of any env, so all are needed, not only the ones being changed.
func localAgeKeyFiles(projectMetadata *project.ProjectMetadata, envs []string) ([]string, error) {
	keyFiles := make([]string, 0, len(envs))
	for _, env := range envs {
		keyFile, err := getAgeIdentityPath(projectMetadata, env)
		if err != nil {
			return nil, err
		}
		keyFiles = append(keyFiles, keyFile)
	}
	return utils.FilterFilesExist(keyFiles)
}

// envRules are the creation rules of the values files of envs, shared by the root and all namespaces.
// They hold the recipients of each env. A namespace can't have the values file of an env it isn't in,
// see [project.Namespace.ValidateLayout].
func envRules(envs []string) []string {
	rules := make([]string, 0, len(envs))
	for _, env := range envs {
		rules = append(rules, internalSOPS.FileNameRule(project.SecretFileName(env)))
	}
	return rules
}

// sharedFileRules are the creation rules of the files shared by several envs, which get the recipients of those envs.
//
// Each such file gets its own rule. One rule for all defaults files would give the defaults
// of a namespace to envs the namespace isn't in.
func sharedFileRules(projectEnvs []string, namespaceConfigs []config.NamespaceConfig) []internalSOPS.DerivedRule {
	// SOPS matches path regexes against the path relative to the SOPS config, which is in the project root.
	// So the paths are built from an empty root.
	rules := []internalSOPS.DerivedRule{
		{PathRegex: internalSOPS.FilePathRule(filepath.Join(project.SecretsDir(""), project.SecretFileName(""))), Sources: envRules(projectEnvs)},
		{PathRegex: internalSOPS.FilePathRule(project.DockerctlSecretsFile("")), Sources: envRules(projectEnvs)},
	}
	for _, namespaceConfig := range namespaceConfigs {
		defaultsFile := filepath.Join(project.SecretsDir(project.NamespaceDir("", namespaceConfig.Name)), project.SecretFileName(""))
		rules = append(rules, internalSOPS.DerivedRule{
			PathRegex: internalSOPS.FilePathRule(defaultsFile),
			Sources:   envRules(namespaceConfig.Envs),
		})
	}
	return rules
}

type AddSOPSRecipientArgs struct {
	ProjectPath      string
	ProjectMetadata  *project.ProjectMetadata
	NamespaceConfigs []config.NamespaceConfig
	// ProjectEnvs are all envs of the project, while Envs are the ones to add the recipient to.
	ProjectEnvs []string
	Envs        []string
	Recipient   string
}

func AddSOPSRecipient(ctx context.Context, args AddSOPSRecipientArgs) error {
	sopsFilePaths := []string{}

	rootParameterGroup := project.ParameterGroup{
		IsSecret: true,
		Envs:     args.Envs,
	}

	rootSOPSFilePaths := rootParameterGroup.IterFilesOrdered(args.Envs)
	for i := range rootSOPSFilePaths {
		rootSOPSFilePaths[i] = filepath.Join(project.SecretsDir(args.ProjectPath), rootSOPSFilePaths[i])
	}
	sopsFilePaths = append(sopsFilePaths, rootSOPSFilePaths...)
	sopsFilePaths = append(sopsFilePaths, project.DockerctlSecretsFile(args.ProjectPath))

	for _, namespaceConfig := range args.NamespaceConfigs {
		namespaceEnvs := utils.Intersect(args.Envs, namespaceConfig.Envs)
		if len(namespaceEnvs) == 0 {
			continue // Not deployed to any of the envs, so its hosts must not get the secrets.
		}

		namespace := project.NewNamespace(namespaceConfig.Name, namespaceConfig.Envs)
		namespaceDir := project.NamespaceDir(args.ProjectPath, namespace.Name)

		// No full namepsace.Validate needed here.
		if err := namespace.ValidateLayout(namespaceDir); err != nil {
			return fmt.Errorf("validating filesystem layout of namespace %s: %w", namespace.Name, err)
		}

		namespaceSopsFilePaths, err := namespace.IterSecretFilesOrdered(namespaceEnvs)
		if err != nil {
			return fmt.Errorf("iterating secret files of namespace %s: %w", namespace.Name, err)
		}

		for i := range namespaceSopsFilePaths {
			namespaceSopsFilePaths[i] = filepath.Join(project.SecretsDir(namespaceDir), namespaceSopsFilePaths[i])
		}

		sopsFilePaths = append(sopsFilePaths, namespaceSopsFilePaths...)
	}

	sopsFilePaths, err := utils.FilterFilesExist(sopsFilePaths)
	if err != nil {
		return err
	}

	ageKeyFiles, err := localAgeKeyFiles(args.ProjectMetadata, args.ProjectEnvs)
	if err != nil {
		return err
	}

	funcImplArgs := identity.AddSOPSIdentityArgs{
		SopsConfigPath: project.SOPSConfigFile(args.ProjectPath),
		RecipientRules: envRules(args.Envs),
		DerivedRules:   sharedFileRules(args.ProjectEnvs, args.NamespaceConfigs),
		SopsFilePaths:  sopsFilePaths,
		Recipient:      args.Recipient,
		AgeKeyFiles:    ageKeyFiles,
	}

	if err := identity.AddSOPSIdentity(ctx, funcImplArgs); err != nil {
		return err
	}

	// One SOPS update covers all envs, but the recipient is added once per env.
	for _, env := range args.Envs {
		see.Emit(observability.WithEnv(ctx, env), events.IdentityAdded{
			KeySource: identity.Age,
			Recipient: args.Recipient,
		})
	}
	return nil
}
