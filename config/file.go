package conf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// loadFromEnvFile adds the env vars from a .env file
func (c *Configuration) loadFromEnvFile() error {
	ex, err := os.Executable()
	if err != nil {
		return err
	}

	path := filepath.Dir(ex)
	pathFileEnv := filepath.Join(path, ".env")

	_, err = os.Stat(pathFileEnv)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println(".env file not found in the root directory")
			return nil
		}

		return err
	}

	// Read the whole .env file
	content, err := os.ReadFile(pathFileEnv)
	if err != nil {
		return err
	}

	lines := strings.Split(string(content), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)

		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}

		key := strings.TrimSpace(parts[0])
		value := strings.TrimSpace(parts[1])

		// Set it in the env only when the variable is not there
		if _, found := os.LookupEnv(key); !found {
			err = os.Setenv(key, value)
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// loadSecretFiles reads the secret values from files: OTLP headers and the Pyroscope basic auth
func (cfg *Configuration) loadSecretFiles() error {
	if cfg.Tracing.HeadersFile != "" {
		values, err := readSecretValues(cfg.Tracing.HeadersFile)
		if err != nil {
			return fmt.Errorf("invalid OTLP headers file %s: %w", cfg.Tracing.HeadersFile, err)
		}

		cfg.Tracing.Headers = values
	}

	if cfg.Pyroscope.BasicAuthFile != "" {
		values, err := readSecretValues(cfg.Pyroscope.BasicAuthFile)
		if err != nil {
			return fmt.Errorf("invalid Pyroscope basic auth file %s: %w", cfg.Pyroscope.BasicAuthFile, err)
		}

		username, ok := values["username"]
		if !ok || username == "" {
			return fmt.Errorf("Pyroscope basic auth file %s must contain username", cfg.Pyroscope.BasicAuthFile)
		}

		password, ok := values["password"]
		if !ok || password == "" {
			return fmt.Errorf("Pyroscope basic auth file %s must contain password", cfg.Pyroscope.BasicAuthFile)
		}

		cfg.Pyroscope.BasicAuthUser = string(username)
		cfg.Pyroscope.BasicAuthPassword = password
	}

	return nil
}
