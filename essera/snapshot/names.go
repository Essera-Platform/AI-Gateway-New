package snapshot

import (
	"slices"
	"strings"
)

// PublicName is the name people see and call a model by: its key without the geography of a
// Bedrock inference profile or the vendor Bedrock puts first, which would name Bedrock
// ("anthropic.claude-fable-5" and "us.anthropic.claude-fable-5" are "claude-fable-5", as
// Anthropic itself calls it). A vendor is a plain word before the first dot with a letter after
// it, so a version's dot stays ("gpt-5.4", "llama3.1-70b").
func PublicName(key string) string {
	name := key
	for _, prefix := range geographyPrefixes {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			name = rest
			break
		}
	}
	vendor, rest, found := strings.Cut(name, ".")
	if !found || vendor == "" || rest == "" || rest[0] < 'a' || rest[0] > 'z' {
		return name
	}
	for _, r := range vendor {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return name
		}
	}
	return rest
}

// ModelKey is the key of the provider's model a request named, by its key or its public name;
// the name itself when the provider has no such model.
func (v *View) ModelKey(providerKey, name string) string {
	provider := v.providers[providerKey]
	if provider == nil || v.models[providerKey+"/"+name] != nil {
		return name
	}
	for _, model := range provider.Models {
		if PublicName(model.Key) == name {
			return model.Key
		}
	}
	return name
}

// ModelKeys are the keys of every provider's model a name stands for, by its key or its public
// name; the name alone when none has it.
func (v *View) ModelKeys(name string) []string {
	var keys []string
	for _, provider := range v.Providers() {
		for _, model := range provider.Models {
			if (model.Key == name || PublicName(model.Key) == name) && !slices.Contains(keys, model.Key) {
				keys = append(keys, model.Key)
			}
		}
	}
	if len(keys) == 0 {
		return []string{name}
	}
	return keys
}
