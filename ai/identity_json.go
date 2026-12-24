package ai

import (
	"bytes"
	"encoding/json"
	"errors"
)

// Identity is plain JSON upstream (utils/identity.ts). Keep its object order,
// optional-field presence and unknown fields when loading and persisting it.
type identityJSONField struct {
	key string
	raw json.RawMessage
}

type identityJSONValue struct {
	key     string
	value   any
	present bool
}

func decodeIdentityJSON(data []byte) ([]identityJSONField, error) {
	object, err := decodeOrderedJSONFields(data)
	if err != nil {
		return nil, errors.New("ai: client identity must be a JSON object")
	}
	fields := make([]identityJSONField, 0, len(object.keys))
	for _, key := range object.keys {
		fields = append(fields, identityJSONField{key: key, raw: object.values[key]})
	}
	return fields, nil
}

// marshalIdentityJSON re-emits a loaded identity object, applying the fields the
// caller sets and dropping the ones it clears. Members the port does not model
// keep their position, as JavaScript property assignment does.
func marshalIdentityJSON(original []identityJSONField, fields ...identityJSONValue) ([]byte, error) {
	var object orderedJSONFields
	for _, field := range original {
		object.set(field.key, field.raw)
	}
	for _, field := range fields {
		if !field.present {
			object.remove(field.key)
			continue
		}
		raw, err := MarshalJSON(field.value)
		if err != nil {
			return nil, err
		}
		object.set(field.key, raw)
	}
	return object.marshal()
}

func (a ClientAttribution) MarshalJSON() ([]byte, error) {
	categoriesPresent := a.Categories != nil
	if !categoriesPresent {
		// A loaded attribution may carry an explicit `"categories": null`;
		// plain JSON preserves that member, while a nil Go slice alone cannot
		// distinguish it from an absent member (upstream identity.ts is plain
		// JSON).
		for _, field := range a.jsonFields {
			if field.key == "categories" && isJSONNull(field.raw) {
				categoriesPresent = true
				break
			}
		}
	}
	return marshalIdentityJSON(a.jsonFields,
		identityJSONValue{"name", a.Name, true},
		identityJSONValue{"url", a.URL, true},
		identityJSONValue{"categories", a.Categories, categoriesPresent},
	)
}

func (a *ClientAttribution) UnmarshalJSON(data []byte) error {
	fields, err := decodeIdentityJSON(data)
	if err != nil {
		return err
	}
	var decoded ClientAttribution
	for _, field := range fields {
		switch field.key {
		case "name":
			err = json.Unmarshal(field.raw, &decoded.Name)
		case "url":
			err = json.Unmarshal(field.raw, &decoded.URL)
		case "categories":
			err = json.Unmarshal(field.raw, &decoded.Categories)
		}
		if err != nil {
			return err
		}
	}
	decoded.jsonFields = fields
	*a = decoded
	return nil
}

func (i *ClientIdentity) rememberJSONKey(key string) {
	for _, field := range i.jsonFields {
		if field.key == key {
			return
		}
	}
	i.jsonFields = append(i.jsonFields, identityJSONField{key: key})
}

func (i ClientIdentity) MarshalJSON() ([]byte, error) {
	var userAgent any = i.UserAgent
	custom := i.CustomUserAgent
	if custom == nil && i.UserAgent != "" && i.UserAgent != "short" && i.UserAgent != "detailed" {
		custom = &i.UserAgent
	}
	if custom != nil {
		encoded, err := marshalIdentityJSON(i.userAgentFields, identityJSONValue{"custom", *custom, true})
		if err != nil {
			return nil, err
		}
		userAgent = json.RawMessage(encoded)
	} else if i.userAgentObject {
		// A loaded object mode without a custom member round-trips as the
		// object it was.
		encoded, err := marshalIdentityJSON(i.userAgentFields)
		if err != nil {
			return nil, err
		}
		userAgent = json.RawMessage(encoded)
	}
	return marshalIdentityJSON(i.jsonFields,
		identityJSONValue{"userAgent", userAgent, i.UserAgent != "" || custom != nil || i.userAgentSet},
		identityJSONValue{"version", i.Version, i.Version != "" || i.VersionSet},
		identityJSONValue{"client", i.Client, i.Client != "" || i.ClientSet},
		identityJSONValue{"attribution", i.Attribution, i.Attribution != nil || i.AttributionSet},
	)
}

// isJSONNull reports whether raw is the JSON null literal.
func isJSONNull(raw []byte) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func (i *ClientIdentity) UnmarshalJSON(data []byte) error {
	fields, err := decodeIdentityJSON(data)
	if err != nil {
		return err
	}
	var decoded ClientIdentity
	for _, field := range fields {
		switch field.key {
		case "userAgent":
			decoded.userAgentSet = true
			if bytes.HasPrefix(bytes.TrimSpace(field.raw), []byte("{")) {
				decoded.userAgentObject = true
				decoded.userAgentFields, err = decodeIdentityJSON(field.raw)
				if err == nil {
					// An object without a custom member keeps its presence (the
					// members round-trip) but is not a custom user agent; the
					// reference's mode stays the object, whose `custom` is
					// undefined.
					for _, modeField := range decoded.userAgentFields {
						if modeField.key != "custom" {
							continue
						}
						var custom string
						if err = json.Unmarshal(modeField.raw, &custom); err == nil {
							decoded.CustomUserAgent = &custom
						}
					}
				}
			} else {
				err = json.Unmarshal(field.raw, &decoded.UserAgent)
			}
		case "attribution":
			decoded.AttributionSet = true
			err = json.Unmarshal(field.raw, &decoded.Attribution)
		case "version":
			// The reference resolves this with `identity?.version ?? PI_AI_VERSION`
			// (utils/identity.ts:63), so a JSON null reads as absent while "" stays
			// an explicit empty version (D431).
			if !isJSONNull(field.raw) {
				decoded.VersionSet = true
				err = json.Unmarshal(field.raw, &decoded.Version)
			}
		case "client":
			// pi v1.11.0 aaf8155f3 resolves the token with `identity?.client ??
			// "pi-ai"`, so a JSON null reads as absent while "" stays explicit.
			if !isJSONNull(field.raw) {
				decoded.ClientSet = true
				err = json.Unmarshal(field.raw, &decoded.Client)
			}
		}
		if err != nil {
			return err
		}
	}
	decoded.jsonFields = fields
	*i = decoded
	return nil
}
