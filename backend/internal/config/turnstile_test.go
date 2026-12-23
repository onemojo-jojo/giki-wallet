package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateTurnstileSettingsRejectsProductionTestSecret(t *testing.T) {
	err := ValidateTurnstileSettings("production", "1x0000000000000000000000000000000AA", "giktransport.giki.edu.pk")
	require.Error(t, err)
	require.Contains(t, err.Error(), "test secret")
}

func TestValidateTurnstileSettingsRejectsEmptyParsedHostnames(t *testing.T) {
	err := ValidateTurnstileSettings("production", "real-secret", " , , ")
	require.Error(t, err)
	require.Contains(t, err.Error(), "at least one hostname")
}

func TestValidateTurnstileSettingsRejectsLocalHostnamesInProduction(t *testing.T) {
	err := ValidateTurnstileSettings("production", "real-secret", "localhost,giktransport.giki.edu.pk")
	require.Error(t, err)
	require.Contains(t, err.Error(), "local hostname")
}

func TestValidateTurnstileSettingsAllowsLocalTestCredentials(t *testing.T) {
	err := ValidateTurnstileSettings("development", "1x0000000000000000000000000000000AA", "localhost,127.0.0.1")
	require.NoError(t, err)
}

func TestValidateTurnstileSettingsAllowsProductionHostnames(t *testing.T) {
	err := ValidateTurnstileSettings("production", "real-secret", "giktransport.giki.edu.pk")
	require.NoError(t, err)
}
