package coding

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
)

type radiusCreditPoolState struct {
	provider string
	modelID  string
	pool     string
}

// HandleRadiusBillingResponse records the latest HTTP 2xx response's Radius
// credit pool and returns the overflow warning when the same model moves from
// membership credits to pay-as-you-go (pi v1.11.0 5262a58d0 core/radius.ts
// handleRadiusBillingResponse). Requests whose model is not on pi-messages and
// responses without a valid pool clear the stored state.
func HandleRadiusBillingResponse(session *AgentSession, model *ai.Model, response ai.ProviderResponse) string {
	pool := ""
	if model != nil && model.API == ai.APIPiMessages {
		pool = response.Headers["x-radius-credit-pool"]
	}
	if pool != "plan" && pool != "payg" {
		if session != nil {
			session.setRadiusCreditPool(nil)
		}
		return ""
	}
	previous := GetRadiusCreditPool(session, model)
	if session != nil {
		session.setRadiusCreditPool(&radiusCreditPoolState{provider: model.Provider, modelID: model.ID, pool: pool})
	}
	if previous == "plan" && pool == "payg" {
		return "Your Radius membership credits have been used up. This model is now using pay-as-you-go credits."
	}
	return ""
}

// GetRadiusCreditPool returns the latest Radius credit pool observed for the
// session's model, or "" when none was observed or the model is not on
// pi-messages (pi v1.11.0 fae621042 core/radius.ts getRadiusCreditPool).
func GetRadiusCreditPool(session *AgentSession, model *ai.Model) string {
	if session == nil || model == nil || model.API != ai.APIPiMessages {
		return ""
	}
	state := session.radiusCreditPool()
	if state == nil || state.provider != model.Provider || state.modelID != model.ID {
		return ""
	}
	return state.pool
}

// RadiusMcpURL is core/radius.ts RADIUS_MCP_URL (pi v1.4.0, 4a080252).
// Like upstream, it targets the hosted gateway, not PI_RADIUS_GATEWAY.
const RadiusMcpURL = ai.DefaultRadiusGateway + "/mcp"

// PrepareRadiusMcpServerConfig returns the global Radius server update offered
// by interactive-mode.ts offerRadiusMcpServer. A nil config means it already
// uses the Radius login. Project config is deliberately excluded.
func PrepareRadiusMcpServerConfig(agentDir string) (string, json.RawMessage) {
	loaded := LoadMcpConfig(McpConfigLoadOptions{AgentDir: agentDir})
	name := "radius"
	existing := false
	keys := []string{"url"}
	values := map[string]json.RawMessage{"url": mustMarshalJSON(RadiusMcpURL)}
	for _, server := range loaded.Servers {
		if server.Config.IsHTTP() && strings.TrimRight(server.Config.URL, "/") == RadiusMcpURL {
			if server.Config.Auth != nil && server.Config.Auth.Provider == "radius" {
				return "", nil
			}
			name = server.Name
			existing = true
			// Keep the original object, including unknown fields and key order,
			// as upstream spreads the validated (but unprojected) config.
			keys, values, _ = readJSONObjectOrdered(server.raw)
			break
		}
	}
	if !existing {
		// Pick a free name instead of replacing an unrelated server: a taken
		// `radius` yields `radius-mcp`, then `radius-mcp-2`, and so on (pi v1.5.2
		// core/radius-mcp.ts planRadiusMcpServer).
		namespaces := make(map[string]bool, len(loaded.Servers))
		for _, server := range loaded.Servers {
			namespaces[McpNamespace(server.Name)] = true
		}
		for suffix := 1; namespaces[McpNamespace(name)]; suffix++ {
			if suffix == 1 {
				name = "radius-mcp"
			} else {
				name = "radius-mcp-" + strconv.Itoa(suffix)
			}
		}
	}
	if _, exists := values["auth"]; !exists {
		keys = append(keys, "auth")
	}
	values["auth"] = json.RawMessage(`{"provider":"radius"}`)
	delete(values, "oauth")
	return name, marshalOrderedObject(keys, values)
}

func (s *AgentSession) radiusCreditPool() *radiusCreditPoolState {
	if s == nil {
		return nil
	}
	s.radiusBillingMu.Lock()
	defer s.radiusBillingMu.Unlock()
	return s.radiusCredit
}

func (s *AgentSession) setRadiusCreditPool(state *radiusCreditPoolState) {
	if s == nil {
		return
	}
	s.radiusBillingMu.Lock()
	s.radiusCredit = state
	s.radiusBillingMu.Unlock()
}
