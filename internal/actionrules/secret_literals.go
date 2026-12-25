package actionrules

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	actionv1 "github.com/kretto-io/kretto/api/actions/v1alpha1"
)

var (
	// secretNamePattern matches env and header names that usually carry credentials
	secretNamePattern = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|signature|cookie|authorization|client[_-]?secret)`)
	// credentialArgPattern matches a command-line argument that passes a secret by value: --password=x, token=x, api_key=x
	credentialArgPattern = regexp.MustCompile(`(?i)(^|[^a-z0-9])(password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|private[_-]?key|credential|client[_-]?secret)=`)
	// urlUserinfoPattern matches a URL with credentials in the authority part: scheme://user:pass@host
	urlUserInfoPattern = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:[^/\s@]+@`)
)

// SecretLiteralWarnings returns lint warnings about credentials stored as literals in the Action
// definition instead of Secret references
func SecretLiteralWarnings(action *actionv1.Action) []string {
	if action == nil || action.Spec.Spec == nil {
		return nil
	}

	spec := action.Spec.Spec

	var warnings []string

	if spec.Container != nil {
		warnings = append(warnings, containerSecretWarnings("spec.containers", spec.Container)...)
	}

	for i := range spec.InitContainers {
		warnings = append(warnings, containerSecretWarnings(fmt.Sprintf("spec.initContainers[%d]", i), &spec.InitContainers[i])...)
	}

	for i := range spec.Sidecars {
		warnings = append(warnings, containerSecretWarnings(fmt.Sprintf("spec.sidecars[%d]", i), &spec.Sidecars[i])...)
	}

	if action.Spec.Params != nil {
		warnings = append(warnings, webhookSecretWarnings(action.Spec.Params.Completion.Webhook)...)
	}

	return warnings
}

// containerSecretWarnings checks the env, command and args of one container
func containerSecretWarnings(path string, container *actionv1.Container) []string {
	var warnings []string

	for i, env := range container.Env {
		if env.Value == "" || env.ValueFrom != nil || !secretNamePattern.MatchString(env.Name) {
			continue
		}

		warnings = append(warnings, fmt.Sprintf("%s.env[%d] (%s) has a literal value: move it to a Secret and use valueFrom.secretKeyRef", path, i, env.Name))
	}

	for i, command := range container.Command {
		if credentialArgument(command) {
			warnings = append(warnings, fmt.Sprintf("%s.command[%d] looks like a credential literal: pass secrets through env valueFrom.secretKeyRef", path, i))
		}
	}

	for i, arg := range container.Args {
		if credentialArgument(arg) {
			warnings = append(warnings, fmt.Sprintf("%s.args[%d] looks like a credential literal: pass secrets through env valueFrom.secretKeyRef", path, i))
		}
	}

	return warnings
}

// credentialArgument reports whether a command or argument passes a credential by value
func credentialArgument(arg string) bool {
	return credentialArgPattern.MatchString(arg) || urlUserInfoPattern.MatchString(arg)
}

// webhookSecretWarnings checks the literal headers and the URL credentials of the completion webhook
func webhookSecretWarnings(webhook *actionv1.WebhookConfig) []string {
	if webhook == nil {
		return nil
	}

	var warnings []string

	headers := make([]string, 0, len(webhook.Headers))
	for name := range webhook.Headers {
		headers = append(headers, name)
	}

	slices.Sort(headers)

	for _, name := range headers {
		if webhook.Headers[name] == "" || !secretNamePattern.MatchString(name) {
			continue
		}

		warnings = append(warnings, fmt.Sprintf("params.completion.webhook.headers[%q] has a literal value: move it to a Secret and use headersFromSecrets", name))
	}

	warnings = append(warnings, urlSecretWarnings("params.completion.webhook.url", webhook.URL)...)

	if webhook.Proxy != nil {
		warnings = append(warnings, urlSecretWarnings("params.completion.webhook.proxy.url", webhook.Proxy.URL)...)
	}

	return warnings
}

// urlSecretWarnings reports credentials embedded in a URL: userinfo or secret-like query parameters
func urlSecretWarnings(path, raw string) []string {
	if raw == "" {
		return nil
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return nil
	}

	var warnings []string

	if parsed.User != nil {
		warnings = append(warnings, fmt.Sprintf("%s contains credentials in the URL authority: move them to the webhook auth", path))
	}

	query := parsed.Query()

	names := make([]string, 0, len(query))
	for name := range query {
		names = append(names, name)
	}

	slices.Sort(names)

	for _, name := range names {
		if secretQueryParam(name) {
			warnings = append(warnings, fmt.Sprintf("%s has a secret-like query parameter %q: move it to the webhook auth of headersFromSecrets", path, name))
		}
	}

	return warnings
}

// secretQueryParam reports whether a URL query parameter name usually carries a credential
func secretQueryParam(name string) bool {
	lower := strings.ToLower(name)
	if lower == "key" || lower == "sig" || lower == "signature" {
		return true
	}

	return secretNamePattern.MatchString(name)
}
