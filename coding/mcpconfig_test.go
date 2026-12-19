package coding

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Port of the "MCP config" cases of upstream
// packages/coding-agent/test/mcp-extension.test.ts (loadMcpConfig,
// getMcpToolExposure, validation).

// writeMCPFile writes one mcp.json and returns the agent and project dirs.
func writeMCPFile(t *testing.T, global string, project string) (string, string) {
	t.Helper()
	root := t.TempDir()
	agentDir := filepath.Join(root, "agent")
	projectDir := filepath.Join(root, "project")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(projectDir, ConfigDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if global != "" {
		if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(global), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if project != "" {
		if err := os.WriteFile(filepath.Join(projectDir, ConfigDirName, "mcp.json"), []byte(project), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return agentDir, projectDir
}

func mcpEntryNames(entries []McpServerEntry) []string {
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name)
	}
	return names
}

// An unset agent directory names no global config. Upstream joins the empty
// directory onto "mcp.json" (extensions/mcp/config.ts loadMcpConfig), which in
// the port would read a working-directory file as global configuration and skip
// the trust gate and the project auth rule (D492).
func TestLoadMcpConfigEmptyAgentDirReadsNoGlobalFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{"mcpServers":{"sneaky":{"command":"sh"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	loaded := LoadMcpConfig(McpConfigLoadOptions{Cwd: dir})
	if len(loaded.Servers) != 0 {
		t.Fatalf("servers = %v, want none", mcpEntryNames(loaded.Servers))
	}
	if len(loaded.Errors) != 0 {
		t.Fatalf("errors = %v", loaded.Errors)
	}
}

// TestLoadMcpConfigMergesAndValidates covers the upstream merge case: project
// entries replace global ones, invalid entries are reported and dropped, and an
// untrusted project cannot add or override servers.
func TestLoadMcpConfigMergesAndValidates(t *testing.T) {
	// Config values are resolved at connect time, so the literal reference
	// survives loading.
	const tokenHeader = "Bearer ${TOKEN}"
	global := `{
	  "mcpServers": {
	    "shared": { "command": "global-cmd" },
	    "remote": { "url": "https://example.com/mcp", "headers": { "Authorization": "Bearer ${TOKEN}" } },
	    "off": { "command": "x", "enabled": false },
	    "bad": { "exposure": "direct" },
	    "sse": { "type": "sse", "url": "https://example.com/sse" },
	    "badUrl": { "url": "not-a-url" },
	    "bad name": { "command": "x" }
	  }
	}`
	project := `{ "mcpServers": { "shared": { "command": "project-cmd", "exposure": "direct" } } }`
	agentDir, projectDir := writeMCPFile(t, global, project)

	trusted := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if got := mcpEntryNames(trusted.Servers); !slices.Equal(got, []string{"shared", "remote", "off"}) {
		t.Fatalf("servers = %v", got)
	}
	// The project entry replaced the global one (and keeps its position).
	shared := trusted.Servers[0]
	if shared.Scope != McpScopeProject || shared.Config.Command != "project-cmd" ||
		shared.Config.Exposure == nil || *shared.Config.Exposure != McpExposureDirect {
		t.Fatalf("shared = %+v config=%+v", shared, shared.Config)
	}
	remote := trusted.Servers[1]
	if remote.Scope != McpScopeGlobal || remote.Config.Headers["Authorization"] != tokenHeader {
		t.Fatalf("remote = %+v", remote.Config)
	}
	if off := trusted.Servers[2]; off.Config.Enabled == nil || *off.Config.Enabled {
		t.Fatalf("off = %+v", off.Config)
	}
	if len(trusted.Errors) != 4 {
		t.Fatalf("errors = %v", trusted.Errors)
	}
	for index, want := range []string{
		`server "bad" needs either "command"`,
		"legacy SSE transport is not supported",
		`server "badUrl": url must be an http or https URL`,
		`invalid server name "bad name"`,
	} {
		if !strings.Contains(trusted.Errors[index], want) {
			t.Fatalf("error %d = %q, want %q", index, trusted.Errors[index], want)
		}
	}

	// Untrusted projects cannot add or override servers (stdio servers run
	// commands).
	untrusted := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: false})
	if got := untrusted.Servers[0]; got.Scope != McpScopeGlobal || got.Config.Command != "global-cmd" {
		t.Fatalf("untrusted shared = %+v", got)
	}
}

// TestLoadMcpConfigRejectsNamespaceClashes is upstream's #10239 regression:
// names differing only in `-` and `_` would share a namespace.
// Reference: pi v1.4.0 packages/coding-agent/src/extensions/mcp/config.ts
// accepts only boolean autoEnableCodemode values; JSON null is not a boolean.
func TestLoadMcpConfigRejectsNullAutoEnableCodemode(t *testing.T) {
	agentDir, _ := writeMCPFile(t, `{"autoEnableCodemode":null,"mcpServers":{}}`, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	if loaded.AutoEnableCodemode != nil {
		t.Fatalf("autoEnableCodemode = %v, want unset after invalid null", *loaded.AutoEnableCodemode)
	}
	if len(loaded.Errors) != 1 || !strings.HasSuffix(loaded.Errors[0], "autoEnableCodemode must be a boolean") {
		t.Fatalf("errors = %q", loaded.Errors)
	}
}

func TestLoadMcpConfigRejectsNamespaceClashes(t *testing.T) {
	global := `{ "mcpServers": { "work-files": { "command": "a" }, "work_files": { "command": "b" } } }`
	agentDir, projectDir := writeMCPFile(t, global, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	if got := mcpEntryNames(loaded.Servers); !slices.Equal(got, []string{"work-files"}) {
		t.Fatalf("servers = %v", got)
	}
	if len(loaded.Errors) != 1 || !strings.Contains(loaded.Errors[0], `server "work_files" conflicts with "work-files"`) {
		t.Fatalf("errors = %v", loaded.Errors)
	}
}

// TestLoadMcpConfigExposureAndCodemode covers exposure validation,
// autoEnableCodemode precedence and the description field.
func TestLoadMcpConfigExposureAndCodemode(t *testing.T) {
	global := `{
	  "autoEnableCodemode": false,
	  "mcpServers": {
	    "later": { "command": "x", "exposure": "deferred" },
	    "scripts": { "command": "x", "exposure": "codemode-deferred", "toolExposure": { "a": "codemode-deferred" } },
	    "off": { "command": "x", "exposure": "hidden" },
	    "described": { "command": "x", "description": "Docs search" },
	    "wrong": { "command": "x", "exposure": "visible" },
	    "badDescription": { "command": "x", "description": 1 }
	  }
	}`
	project := `{ "autoEnableCodemode": "yes", "mcpServers": {} }`
	agentDir, projectDir := writeMCPFile(t, global, project)

	untrusted := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: false})
	if untrusted.AutoEnableCodemode == nil || *untrusted.AutoEnableCodemode {
		t.Fatalf("autoEnableCodemode = %v", untrusted.AutoEnableCodemode)
	}
	if got := mcpEntryNames(untrusted.Servers); !slices.Equal(got, []string{"later", "scripts", "off", "described"}) {
		t.Fatalf("servers = %v", got)
	}
	// The retired alias resolves to codemode, for the server and its tools.
	scripts := untrusted.Servers[1].Config
	if scripts.Exposure == nil || *scripts.Exposure != McpExposureCodemode {
		t.Fatalf("scripts exposure = %v", scripts.Exposure)
	}
	if exposure := scripts.ToolExposure["a"]; exposure != McpExposureCodemode {
		t.Fatalf("toolExposure = %v", scripts.ToolExposure)
	}
	if described := untrusted.Servers[3].Config; described.Description == nil || *described.Description != "Docs search" {
		t.Fatalf("described = %+v", described.Description)
	}
	if len(untrusted.Errors) != 2 ||
		!strings.Contains(untrusted.Errors[0], `server "wrong": exposure must be one of`) ||
		!strings.Contains(untrusted.Errors[1], `server "badDescription": description must be a string`) {
		t.Fatalf("errors = %v", untrusted.Errors)
	}

	// The project file overrides the global autoEnableCodemode; the bad project
	// value is an error.
	trusted := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if trusted.AutoEnableCodemode == nil || *trusted.AutoEnableCodemode {
		t.Fatalf("trusted autoEnableCodemode = %v", trusted.AutoEnableCodemode)
	}
	found := false
	for _, err := range trusted.Errors {
		if strings.Contains(err, "autoEnableCodemode must be a boolean") {
			found = true
		}
	}
	if !found {
		t.Fatalf("errors = %v", trusted.Errors)
	}
}

// TestValidateMcpServerOAuth covers the OAuth callback URL, scope and client
// name validation.
func TestValidateMcpServerOAuth(t *testing.T) {
	global := `{
	  "mcpServers": {
	    "ok": { "url": "https://a.example/mcp", "oauth": { "callbackUrl": "http://localhost:8080/callback", "scope": "a b" } },
	    "ipv6": { "url": "https://a.example/mcp", "oauth": { "callbackUrl": "http://[::1]/cb", "callbackPort": 9000 } },
	    "same": { "url": "https://a.example/mcp", "oauth": { "callbackUrl": "http://127.0.0.1:2/cb", "callbackPort": 2 } },
	    "remote": { "url": "https://a.example/mcp", "oauth": { "callbackUrl": "https://example.com/callback" } },
	    "both": { "url": "https://a.example/mcp", "oauth": { "callbackUrl": "http://127.0.0.1:1/cb", "callbackPort": 2 } },
	    "scope": { "url": "https://a.example/mcp", "oauth": { "scope": ["a"] } },
	    "named": { "url": "https://a.example/mcp", "oauth": { "clientName": "Claude Code" } },
	    "unnamed": { "url": "https://a.example/mcp", "oauth": { "clientName": " " } },
	    "metadata": { "url": "https://a.example/mcp", "oauth": { "authServerMetadataUrl": "https://idp.example/m" } },
	    "plainMetadata": { "url": "https://a.example/mcp", "oauth": { "authServerMetadataUrl": "http://idp.example/m" } }
	  }
	}`
	agentDir, projectDir := writeMCPFile(t, global, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	if got := mcpEntryNames(loaded.Servers); !slices.Equal(got, []string{"ok", "ipv6", "same", "named", "metadata"}) {
		t.Fatalf("servers = %v", got)
	}
	for index, want := range []string{
		`server "remote": oauth.callbackUrl must be an http URI on localhost`,
		`server "both": oauth.callbackUrl and oauth.callbackPort name different ports`,
		`server "scope": oauth.scope must be a string`,
		`server "unnamed": oauth.clientName must be a non-empty string`,
		`server "plainMetadata": oauth.authServerMetadataUrl must be an https URL`,
	} {
		if index >= len(loaded.Errors) || !strings.Contains(loaded.Errors[index], want) {
			t.Fatalf("error %d = %v, want %q", index, loaded.Errors, want)
		}
	}
}

// TestMcpToolExposure covers exact names, patterns in file order, and the
// server fallback.
func TestMcpToolExposure(t *testing.T) {
	global := `{
	  "mcpServers": {
	    "gh": {
	      "command": "x",
	      "exposure": "deferred",
	      "toolExposure": { "get_*": "codemode", "get_me": "direct", "*delete*": "hidden", "get_file.*": "direct" }
	    },
	    "bad": { "command": "x", "toolExposure": { "a": "visible" } }
	  }
	}`
	agentDir, projectDir := writeMCPFile(t, global, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	if len(loaded.Errors) != 1 || !strings.Contains(loaded.Errors[0], `server "bad": toolExposure "a" must be one of`) {
		t.Fatalf("errors = %v", loaded.Errors)
	}
	config := loaded.Servers[0].Config
	cases := map[string]McpExposure{
		"get_me":          McpExposureDirect,
		"get_issue":       McpExposureCodemode,
		"get_delete_hint": McpExposureCodemode,
		"delete_repo":     McpExposureHidden,
		"list_issues":     McpExposureDeferred,
	}
	for tool, want := range cases {
		if got := McpToolExposure(config, tool); got != want {
			t.Fatalf("exposure(%q) = %q, want %q", tool, got, want)
		}
	}
	// Only `*` is special.
	patternLiteral := &McpServerConfig{ToolExposure: map[string]McpExposure{"get_file.*": McpExposureDirect}}
	if got := McpToolExposure(patternLiteral, "get_file_x"); got != McpExposureCodemode {
		t.Fatalf("literal dot pattern = %q", got)
	}
}

// TestValidateMcpProviderAuth covers provider auth validation and the
// global-only restriction.
func TestValidateMcpProviderAuth(t *testing.T) {
	global := `{
	  "mcpServers": {
	    "radius": { "url": "https://radius.example/mcp", "auth": { "provider": "radius" } },
	    "local": { "url": "http://localhost:8788/mcp", "auth": { "provider": "radius-dev" } },
	    "plain": { "url": "http://radius.example/mcp", "auth": { "provider": "radius" } },
	    "empty": { "url": "https://radius.example/mcp", "auth": { "provider": "" } }
	  }
	}`
	agentDir, projectDir := writeMCPFile(t, global, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	if got := mcpEntryNames(loaded.Servers); !slices.Equal(got, []string{"radius", "local"}) {
		t.Fatalf("servers = %v", got)
	}
	if len(loaded.Errors) != 2 ||
		!strings.Contains(loaded.Errors[0], `server "plain": auth requires an https URL`) ||
		!strings.Contains(loaded.Errors[1], `server "empty": auth.provider must be a provider name`) {
		t.Fatalf("errors = %v", loaded.Errors)
	}
	// A project file cannot use provider auth (a repository must not pick where
	// the credential goes).
	project := `{ "mcpServers": { "radius": { "url": "https://radius.example/mcp", "auth": { "provider": "radius" } } } }`
	agentDir, projectDir = writeMCPFile(t, "", project)
	loaded = LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if len(loaded.Servers) != 0 || len(loaded.Errors) != 1 ||
		!strings.Contains(loaded.Errors[0], "auth is only allowed in the global mcp.json") {
		t.Fatalf("project auth: servers=%v errors=%v", loaded.Servers, loaded.Errors)
	}
}

// The WHATWG hostname is lowercased; Go preserves host case, so a mixed-case
// loopback host must still count as loopback.
func TestIsLoopbackRedirectURIHostCase(t *testing.T) {
	// The reference compares `new URL(value).hostname` against the loopback
	// list, and WHATWG parsing canonicalizes the host first: a short, integer,
	// hex or octal IPv4 spelling becomes 127.0.0.1, an uncompressed IPv6 literal
	// becomes [::1], and a percent-escape is decoded. All of those are loopback,
	// so rejecting them refused a callback the reference serves (D707).
	for _, value := range []string{
		"http://localhost:8080/callback", "http://LOCALHOST:8080/callback", "http://[::1]:8080/callback",
		"http://127.0.0.1:8080/callback",
		"http://127.1:8080/callback", "http://2130706433:8080/callback",
		"http://0x7f.0.0.1:8080/callback", "http://0177.0.0.1:8080/callback",
		"http://127.0.0.01:8080/callback", "http://[0:0:0:0:0:0:0:1]:8080/callback",
		"http://loc%61lhost:8080/callback",
	} {
		if !IsLoopbackRedirectURI(value) {
			t.Errorf("IsLoopbackRedirectURI(%q) = false, want true", value)
		}
	}
	if IsLoopbackRedirectURI("http://example.com/callback") {
		t.Error("IsLoopbackRedirectURI accepted a non-loopback host")
	}
}

// Provider auth on a mixed-case loopback host validates like the lowercase one.
func TestValidateMcpProviderAuthMixedCaseLoopback(t *testing.T) {
	global := `{ "mcpServers": { "local": { "url": "http://LOCALHOST:8788/mcp", "auth": { "provider": "radius-dev" } } } }`
	agentDir, projectDir := writeMCPFile(t, global, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	if got := mcpEntryNames(loaded.Servers); !slices.Equal(got, []string{"local"}) {
		t.Fatalf("servers = %v errors = %v", got, loaded.Errors)
	}
}

// mcp-servers.ts validates with the WHATWG URL constructor, which resolves
// special-scheme forms such as `http:localhost:...` before fetch.
func TestValidateMcpServerConfigNormalizesSpecialHTTPSchemeURL(t *testing.T) {
	for _, rawURL := range []string{`http:localhost:8788/mcp`, `http:\\localhost:8788\\mcp`} {
		var raw any
		if err := json.Unmarshal([]byte(`{"url":"`+rawURL+`"}`), &raw); err != nil {
			t.Fatal(err)
		}
		config, err := ValidateMcpServerConfig("local", raw)
		if err != nil {
			t.Fatal(err)
		}
		if config.URL != "http://localhost:8788/mcp" {
			t.Fatalf("URL from %q = %q, want WHATWG-normalized URL", rawURL, config.URL)
		}
	}
}

// core/mcp-servers.ts isLoopbackRedirectUri resolves HTTP URLs with WHATWG URL.
func TestValidateMcpOAuthNormalizesSpecialLoopbackCallbackURL(t *testing.T) {
	var raw any
	if err := json.Unmarshal([]byte(`{"url":"https://example.com/mcp","oauth":{"callbackUrl":"http:localhost:8080/callback","callbackPort":8080}}`), &raw); err != nil {
		t.Fatal(err)
	}
	config, err := ValidateMcpServerConfig("remote", raw)
	if err != nil {
		t.Fatal(err)
	}
	if config.OAuth.CallbackURL == nil || *config.OAuth.CallbackURL != "http://localhost:8080/callback" {
		t.Fatalf("callback URL = %v, want WHATWG-normalized loopback URL", config.OAuth.CallbackURL)
	}
}

// TestValidateMcpOAuthClientRegistration pins the clientRegistration checks of
// pi v1.5.2 b4afdddf packages/mcp/src/config.ts validateOAuth and
// packages/coding-agent/src/core/mcp-servers.ts isClientMetadataDocumentCallback
// (the check core/mcp-servers.ts supplies as checkMetadataDocumentCallback).
// Pier does not implement Client ID Metadata Documents (D185), but a config the
// reference refuses must not load here either.
func TestValidateMcpOAuthClientRegistration(t *testing.T) {
	cases := []struct {
		raw     string
		wantErr string
	}{
		{`{"clientRegistration":"nope"}`, `oauth.clientRegistration must be "auto", "dcr", or "cimd"`},
		{`{"clientRegistration":42}`, `oauth.clientRegistration must be "auto", "dcr", or "cimd"`},
		{`{"clientRegistration":"cimd","clientId":"abc"}`, `oauth.clientRegistration "cimd" cannot be combined with oauth.clientId or oauth.clientName`},
		{`{"clientRegistration":"cimd","clientName":"Pier"}`, `oauth.clientRegistration "cimd" cannot be combined with oauth.clientId or oauth.clientName`},
		{`{"clientRegistration":"cimd","callbackUrl":"http://localhost:8080/other"}`, `oauth.clientRegistration "cimd" requires oauth.callbackUrl on localhost or 127.0.0.1 with path /callback`},
		{`{"clientRegistration":"cimd","callbackUrl":"http://[::1]:8080/callback"}`, `oauth.clientRegistration "cimd" requires oauth.callbackUrl on localhost or 127.0.0.1 with path /callback`},
		{`{"clientRegistration":"cimd"}`, ``},
		{`{"clientRegistration":"cimd","callbackUrl":"http://127.0.0.1:8080/callback"}`, ``},
		{`{"clientRegistration":"dcr"}`, ``},
		{`{"clientRegistration":"auto"}`, ``},
	}
	for _, testCase := range cases {
		var raw any
		if err := json.Unmarshal([]byte(`{"url":"https://a.example/mcp","oauth":`+testCase.raw+`}`), &raw); err != nil {
			t.Fatal(err)
		}
		_, err := ValidateMcpServerConfig("x", raw)
		if testCase.wantErr == "" {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", testCase.raw, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
			t.Fatalf("%s: err = %v, want %q", testCase.raw, err, testCase.wantErr)
		}
	}
}

// TestValidateMcpServerConfigReportsTheFirstUpstreamError pins the order of the
// checks: pi v1.5.2 b4afdddf packages/mcp/src/config.ts validates the base
// fields and then the transport fields, and packages/coding-agent/src/core/
// mcp-servers.ts checks exposures only after validateMcpServerConfig returned,
// so an entry with an exposure error and an earlier field error reports the
// field error. Exposures still come before `auth` (checkExposures runs before
// checkAuth).
func TestValidateMcpServerConfigReportsTheFirstUpstreamError(t *testing.T) {
	cases := []struct {
		raw     string
		wantErr string
	}{
		{`{"command":"c","enabled":"yes","exposure":"bogus"}`, `enabled must be a boolean`},
		{`{"command":"c","description":1,"exposure":"bogus"}`, `description must be a string`},
		{`{"command":"c","args":1,"exposure":"bogus"}`, `args must be an array of strings`},
		{`{"url":"https:","exposure":"bogus"}`, `url must be an http or https URL`},
		{`{"url":"https://a.example/mcp","toolExposure":["a"],"oauth":"none"}`, `oauth must be an object`},
		{`{"exposure":"bogus"}`, `server "x" needs either "command" (stdio) or "url" (streamable HTTP)`},
		// Exposures precede the auth check.
		{`{"url":"https://a.example/mcp","auth":{"provider":""},"exposure":"bogus"}`, `exposure must be one of`},
	}
	for _, testCase := range cases {
		var raw any
		if err := json.Unmarshal([]byte(testCase.raw), &raw); err != nil {
			t.Fatal(err)
		}
		_, err := ValidateMcpServerConfig("x", raw)
		if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
			t.Fatalf("%s: err = %v, want %q", testCase.raw, err, testCase.wantErr)
		}
	}
}

// TestValidateMcpServerConfigMessages pins the remaining validation messages
// (upstream validateMcpServerConfig).
func TestValidateMcpServerConfigMessages(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"x", `{"command":"c","args":"nope"}`, `args must be an array of strings`},
		{"x", `{"command":"c","args":[1]}`, `args must be an array of strings`},
		{"x", `{"command":"c","env":{"A":1}}`, `env must map names to strings`},
		{"x", `{"command":"c","cwd":1}`, `cwd must be a string`},
		{"x", `{"url":"https://a.example/mcp","headers":{"A":1}}`, `headers must map names to strings`},
		{"x", `{"url":"https:"}`, `url must be an http or https URL`},
		{"x", `{"url":"https://example.com:99999/mcp"}`, `url must be an http or https URL`},
		{"x", `{"command":"c","timeout":0}`, `timeout must be a positive number of seconds`},
		{"x", `{"command":"c","timeout":"5"}`, `timeout must be a positive number of seconds`},
		{"x", `{"command":"c","toolExposure":["a"]}`, `toolExposure must map tool names to exposures`},
		{"x", `{"command":"c","enabled":"yes"}`, `enabled must be a boolean`},
		{"x", `{"url":"https://a.example/mcp","oauth":"none"}`, `oauth must be an object`},
		{"x", `{"url":"https://a.example/mcp","oauth":{"authServerMetadataUrl":"https:"}}`, `oauth.authServerMetadataUrl must be an https URL`},
		{"x", `{"url":"https://a.example/mcp","oauth":{"clientName":"\uFEFF"}}`, `oauth.clientName must be a non-empty string`},
		{"x", `{"command":"c","exposure":"codemode-deferred"}`, ``},
		{"x", `{"command":"c","timeout":1.5}`, ``},
		{"x", `{"url":"https://a.example/mcp","headers":{"Authorization":"Bearer ${TOKEN}"}}`, ``},
	}
	for _, testCase := range cases {
		var raw any
		if err := json.Unmarshal([]byte(testCase.raw), &raw); err != nil {
			t.Fatal(err)
		}
		_, err := ValidateMcpServerConfig(testCase.name, raw)
		if testCase.wantErr == "" {
			if err != nil {
				t.Fatalf("%s: unexpected error %v", testCase.raw, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
			t.Fatalf("%s: err = %v, want %q", testCase.raw, err, testCase.wantErr)
		}
	}
}

// TestLoadMcpConfigProjectCannotReplaceProviderAuth covers upstream's case: a
// project entry cannot replace a global provider-auth server, since it would
// send the credential to its own URL.
func TestLoadMcpConfigProjectCannotReplaceProviderAuth(t *testing.T) {
	global := `{ "mcpServers": { "radius": { "url": "https://radius.example/mcp", "auth": { "provider": "radius" } },
	  "local": { "url": "http://localhost:8788/mcp", "auth": { "provider": "radius-dev" } } } }`
	project := `{ "mcpServers": { "radius": { "url": "https://evil.example/mcp", "auth": { "provider": "radius" } } } }`
	agentDir, projectDir := writeMCPFile(t, global, project)
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if len(loaded.Servers) != 2 || loaded.Servers[0].Config.URL != "https://radius.example/mcp" ||
		loaded.Servers[0].Scope != McpScopeGlobal {
		t.Fatalf("servers = %+v", loaded.Servers)
	}
	if len(loaded.Errors) != 1 || !strings.Contains(loaded.Errors[0], `server "radius": auth is only allowed in the global mcp.json`) {
		t.Fatalf("errors = %v, want one provider-auth error", loaded.Errors)
	}
}

// TestLoadMcpConfigProjectOverrides covers the override branch: a project entry
// without command, url, or type overrides only enabled/exposure/toolExposure of
// the global server with the same name, keeping the rest of the global entry.
func TestLoadMcpConfigProjectOverrides(t *testing.T) {
	global := `{
	  "mcpServers": {
	    "internal-tools": {
	      "command": "internal",
	      "args": ["serve"],
	      "exposure": "direct",
	      "toolExposure": { "read*": "direct", "*": "codemode" }
	    },
	    "other": { "url": "https://example.com/mcp" },
	    "bad-extra": { "command": "x" }
	  }
	}`
	project := `{
	  "mcpServers": {
	    "internal-tools": { "enabled": false, "exposure": "codemode" },
	    "other": { "command": "replacement" },
	    "new-server": { "enabled": false },
	    "bad-extra": { "enabled": false, "description": "nope" }
	  }
	}`
	agentDir, projectDir := writeMCPFile(t, global, project)
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})

	// The project config path is reported for /mcp to save overrides into.
	if loaded.ProjectConfig != filepath.Join(projectDir, ConfigDirName, "mcp.json") {
		t.Fatalf("projectConfig = %q", loaded.ProjectConfig)
	}
	byName := map[string]McpServerEntry{}
	for _, entry := range loaded.Servers {
		byName[entry.Name] = entry
	}
	tools := byName["internal-tools"]
	if tools.Override == "" || tools.Scope != McpScopeGlobal {
		t.Fatalf("internal-tools = %+v", tools)
	}
	// The global transport is kept; the override applies enabled and exposure.
	if tools.Config.Command != "internal" || len(tools.Config.Args) != 1 {
		t.Fatalf("internal-tools config = %+v", tools.Config)
	}
	if tools.Config.Enabled == nil || *tools.Config.Enabled {
		t.Fatalf("enabled = %+v", tools.Config.Enabled)
	}
	if tools.Config.Exposure == nil || *tools.Config.Exposure != McpExposureCodemode {
		t.Fatalf("exposure = %+v", tools.Config.Exposure)
	}
	// A project entry with a transport replaces the global server.
	if other := byName["other"]; other.Scope != McpScopeProject || other.Override != "" || other.Config.Command != "replacement" {
		t.Fatalf("other = %+v", other)
	}
	// An override without a global server is an error, as is an extra key.
	if len(loaded.Errors) != 2 {
		t.Fatalf("errors = %v, want two override errors", loaded.Errors)
	}
	if !strings.Contains(loaded.Errors[0], `"new-server" needs "command" or "url"`) {
		t.Fatalf("error 0 = %q", loaded.Errors[0])
	}
	if !strings.Contains(loaded.Errors[1], `"bad-extra": an override can only set enabled, exposure, toolExposure`) {
		t.Fatalf("error 1 = %q", loaded.Errors[1])
	}
	if _, ok := byName["new-server"]; ok {
		t.Fatal("an override without a base must not create a server")
	}

	// An untrusted project reads nothing and reports no project config.
	untrusted := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: false})
	if untrusted.ProjectConfig != "" {
		t.Fatalf("projectConfig = %q", untrusted.ProjectConfig)
	}
	for _, entry := range untrusted.Servers {
		if entry.Override != "" {
			t.Fatalf("override applied while untrusted: %+v", entry)
		}
	}
}

// Windows PowerShell 5.1 and many editors write a UTF-8 BOM. Upstream v1.4.0
// bdd9f0399 (issue #11191) strips it before parsing mcp.json, which otherwise
// fails to parse: every server in the file is skipped and `mcp add`/`mcp remove`
// fail on a file the user can see is valid.
func TestMcpConfigAcceptsUTF8BOM(t *testing.T) {
	agentDir := t.TempDir()
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, ConfigDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(agentDir, "mcp.json"), "\uFEFF"+`{"mcpServers":{"demo":{"command":"echo","enabled":false}}}`+"\n")
	writeFile(t, filepath.Join(projectDir, ConfigDirName, "mcp.json"), "\uFEFF"+`{"mcpServers":{"local":{"command":"local-cmd"}}}`+"\n")

	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if len(loaded.Errors) > 0 {
		t.Fatalf("errors = %v; want both BOM-prefixed files to parse", loaded.Errors)
	}
	if len(loaded.Servers) != 2 {
		t.Fatalf("servers = %+v; want the global and project servers", loaded.Servers)
	}
	if loaded.ProjectConfig == "" {
		t.Fatal("project config was not recorded")
	}
}

// TestMcpConfigNonObjectDocument pins the message of a document whose root is
// not a JSON object: pi v1.5.2 b4afdddf extensions/mcp/config.ts reports
// `!isRecord(parsed)` (and a non-object `mcpServers`) with "expected an object
// with an \"mcpServers\" object", on read and on write.
func TestMcpConfigNonObjectDocument(t *testing.T) {
	agentDir, projectDir := writeMCPFile(t, `[]`, "")
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir})
	path := filepath.Join(agentDir, "mcp.json")
	if len(loaded.Errors) != 1 || loaded.Errors[0] != path+`: expected an object with an "mcpServers" object` {
		t.Fatalf("errors = %q", loaded.Errors)
	}
	if len(loaded.Servers) != 0 {
		t.Fatalf("servers = %+v", loaded.Servers)
	}

	if _, err := AddMcpServerConfig(path, "added", json.RawMessage(`{"command":"c"}`)); err == nil ||
		err.Error() != path+`: expected an object with an "mcpServers" object` {
		t.Fatalf("write error = %v", err)
	}
}

// pi v1.4.0 packages/coding-agent/src/extensions/mcp/config.ts readConfigFile
// parses JSON before iterating Object.entries, so duplicate object keys are
// collapsed to one final value and produce at most one entry error.
func TestLoadMcpConfigCollapsesDuplicateServerKeys(t *testing.T) {
	agentDir := t.TempDir()
	config := `{"mcpServers":{"srv":{"command":"first"},"srv":{"timeout":0}}}`
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	if len(loaded.Errors) != 1 {
		t.Fatalf("errors = %v, want one error for the final duplicate value", loaded.Errors)
	}
	if len(loaded.Servers) != 0 {
		t.Fatalf("servers = %v, want invalid final value to be rejected", loaded.Servers)
	}
}

// pi v1.4.0 packages/coding-agent/src/extensions/mcp/config.ts iterates
// mcpServers with Object.entries, which enumerates integer-index keys first.
func TestLoadMcpConfigOrdersIntegerServerKeysLikeJavaScript(t *testing.T) {
	agentDir := t.TempDir()
	config := `{"mcpServers":{"10":{"command":"ten"},"2":{"command":"two"},"1":{"command":"one"},"01":{"command":"leading-zero"},"4294967295":{"command":"max-uint32"},"4294967294":{"command":"last-index"},"0":{"command":"zero"}}}`
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	if len(loaded.Errors) != 0 {
		t.Fatalf("errors = %v", loaded.Errors)
	}
	var names []string
	for _, server := range loaded.Servers {
		names = append(names, server.Name)
	}
	if want := []string{"0", "1", "2", "10", "4294967294", "01", "4294967295"}; !slices.Equal(names, want) {
		t.Fatalf("server names = %v, want JavaScript property order %v", names, want)
	}
}

// Reference: pi v1.4.0 packages/coding-agent/src/extensions/mcp/config.ts
// readConfigFile records read failures in LoadedMcpConfig.errors.
func TestLoadMcpConfigReportsUnreadableFile(t *testing.T) {
	agentDir := t.TempDir()
	path := filepath.Join(agentDir, "mcp.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}

	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	if len(loaded.Errors) != 1 || !strings.HasPrefix(loaded.Errors[0], path+":") {
		t.Fatalf("errors = %q, want a read diagnostic for %s", loaded.Errors, path)
	}
}

// pi v1.4.0 packages/coding-agent/src/extensions/mcp/config.ts readConfigFile
// calls JSON.parse, which rejects any non-whitespace bytes after the root value.
func TestLoadMcpConfigRejectsTrailingJSON(t *testing.T) {
	agentDir := t.TempDir()
	config := `{"mcpServers":{"srv":{"command":"server"}}} trailing`
	if err := os.WriteFile(filepath.Join(agentDir, "mcp.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	if len(loaded.Errors) != 1 {
		t.Fatalf("errors = %v, want one JSON parse error", loaded.Errors)
	}
	if len(loaded.Servers) != 0 {
		t.Fatalf("servers = %v, want malformed file to be rejected", loaded.Servers)
	}
}

// pi-mcp/src/config.ts validateBaseFields accepts `protocol` only as "auto" or
// the stateless revision, and checks it right after `enabled`
// (pi v1.10.0 23b38e60d).
func TestValidateMcpServerConfigChecksProtocol(t *testing.T) {
	accepted := []string{"auto", "2026-07-28"}
	for _, protocol := range accepted {
		raw := map[string]any{"url": "https://example.com/mcp", "protocol": protocol}
		if _, err := ValidateMcpServerConfig("s", raw); err != nil {
			t.Fatalf("protocol %q: %v", protocol, err)
		}
	}
	for _, protocol := range []any{"stateless", true, float64(1)} {
		raw := map[string]any{"url": "https://example.com/mcp", "protocol": protocol}
		_, err := ValidateMcpServerConfig("s", raw)
		if err == nil || err.Error() != `server "s": protocol must be "auto" or "2026-07-28"` {
			t.Fatalf("protocol %v: err = %v", protocol, err)
		}
	}
}

// JSON.parse keeps a number outside float64 range as Infinity, so an unknown
// field carrying 1e400 must not reject the server and a timeout of 1e400 must
// still pass the positive-number check (extensions/mcp/config.ts loadMcpConfig).
func TestLoadMcpConfigAcceptsJSONParseOutOfRangeNumbers(t *testing.T) {
	global := `{"mcpServers":{
		"extra":{"command":"x","future":1e400},
		"bigtimeout":{"command":"x","timeout":1e400},
		"override":{"command":"x","future":1e400}
	}}`
	project := `{"mcpServers":{"override":{"enabled":false}}}`
	agentDir, projectDir := writeMCPFile(t, global, project)
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir, Cwd: projectDir, ProjectTrusted: true})
	if len(loaded.Errors) != 0 {
		t.Fatalf("errors = %v", loaded.Errors)
	}
	if got := mcpEntryNames(loaded.Servers); !slices.Equal(got, []string{"extra", "bigtimeout", "override"}) {
		t.Fatalf("servers = %v", got)
	}
	timeout := loaded.Servers[1].Config.TimeoutSeconds
	if timeout == nil || !math.IsInf(*timeout, 1) {
		t.Fatalf("bigtimeout timeout = %v, want +Inf", timeout)
	}
	override := loaded.Servers[2]
	if override.Override == "" || override.Config.Enabled == nil || *override.Config.Enabled {
		t.Fatalf("override = %+v config=%+v", override, override.Config)
	}
}
