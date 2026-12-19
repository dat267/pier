package coding

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/tui"
)

// runAuthLogout implements `pi auth logout <provider>` (pi v1.5.2
// cli/auth-logout.ts): it removes the credential a login stored and says which
// kind it removed. Environment variables and models.json config stay, as with
// /logout.
func runAuthLogout(appName string, command *AuthCommand, stdout, stderr io.Writer) int {
	providerRef := ""
	if len(command.Args) > 0 {
		providerRef = command.Args[0]
	}
	// auth-logout.ts tests providerRef === undefined, so an explicit empty
	// argument is a provider ref and reaches the unknown-provider path.
	if len(command.Args) == 0 || strings.HasPrefix(providerRef, "-") || len(command.Args) > 1 {
		_, _ = fmt.Fprintln(stderr, FormatCLIError(fmt.Sprintf("Usage: %s auth logout <provider>", appName)))
		return 1
	}

	refreshOnCreate := false
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		AuthPath:          filepath.Join(GetAgentDir(), "auth.json"),
		AllowModelNetwork: false,
		RefreshOnCreate:   &refreshOnCreate,
	})
	if err != nil {
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Could not read stored credentials: "+err.Error()))
		return 1
	}
	ctx := context.Background()
	stored, err := runtime.ListCredentials(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Could not read stored credentials: "+err.Error()))
		return 1
	}

	var provider *ai.Provider
	if matches := FindMatchingProviders(runtime.GetProviders(), providerRef); len(matches) > 0 {
		provider = matches[0]
	}
	// Providers registered by extensions are not loaded here, so their stored
	// credentials match by id alone.
	credentialID := providerRef
	if provider != nil {
		credentialID = provider.ID
	}
	var credential *ai.CredentialInfo
	for index := range stored {
		if stored[index].ProviderID == credentialID {
			credential = &stored[index]
			break
		}
	}
	if provider == nil && credential == nil {
		_, _ = fmt.Fprintln(stderr, FormatCLIError(fmt.Sprintf("Unknown provider %q.", tui.SanitizeUntrustedText(providerRef))))
		ids := make([]string, 0, len(stored))
		for _, info := range stored {
			// A provider id comes from provider configuration, so it is data (D461).
			ids = append(ids, tui.SanitizeUntrustedText(info.ProviderID))
		}
		// The reference is `stored.map((c) => c.providerId).sort()`, and
		// `Array.prototype.sort` with no comparator compares UTF-16 code units,
		// not bytes: an id holding an astral character or U+FFFD orders
		// differently (D735).
		sort.Slice(ids, func(i, j int) bool { return compareUTF16(ids[i], ids[j]) < 0 })
		listed := "none"
		if len(ids) > 0 {
			listed = strings.Join(ids, ", ")
		}
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Stored credentials: "+listed))
		return 1
	}

	// The name comes from provider configuration, like the stored ids above (D461).
	// The reference takes `provider?.name ?? providerRef`, which falls back only
	// when the name is undefined; Go has no undefined, so a provider's name is
	// used whenever there is one. CreateProvider defaults an empty name to the id,
	// so an empty name cannot reach here anyway.
	providerName := tui.SanitizeUntrustedText(providerRef)
	if provider != nil {
		providerName = tui.SanitizeUntrustedText(provider.Name)
	}
	if credential == nil {
		_, _ = fmt.Fprintf(stdout, "No stored credentials for %s. Environment variables and models.json config are unchanged.\n", providerName)
		return 0
	}

	if err := runtime.Logout(ctx, credential.ProviderID); err != nil {
		if _, ok := errors.AsType[*CredentialSynchronizationError](err); ok {
			_, _ = fmt.Fprintln(stderr, FormatCLIError(fmt.Sprintf("Credentials removed for %s, but local model state could not be synchronized: %s", providerName, err.Error())))
		} else {
			_, _ = fmt.Fprintln(stderr, FormatCLIError("Logout failed: "+err.Error()))
		}
		return 1
	}
	if credential.Type == ai.CredentialOAuth {
		_, _ = fmt.Fprintf(stdout, "Logged out of %s.\n", providerName)
	} else {
		_, _ = fmt.Fprintf(stdout, "Removed stored API key for %s. Environment variables and models.json config are unchanged.\n", providerName)
	}
	return 0
}
