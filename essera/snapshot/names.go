package snapshot

import (
	"cmp"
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

// PublicNames replaces every provider key of the catalog that is not its public name, also
// behind a Bedrock geography ("us.anthropic.claude-fable-5"), with the public name, longest
// first so no key is cut short by another it starts with.
func (v *View) PublicNames() *strings.Replacer {
	v.publicNamesOnce.Do(func() {
		var olds []string
		names := map[string]string{}
		for _, provider := range v.Providers() {
			for _, model := range provider.Models {
				name := PublicName(model.Key)
				if name == model.Key {
					continue
				}
				names[model.Key] = name
				for _, prefix := range geographyPrefixes {
					names[prefix+strings.TrimPrefix(model.Key, geographyPrefixOf(model.Key))] = name
				}
			}
		}
		for old := range names {
			olds = append(olds, old)
		}
		slices.SortFunc(olds, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
		pairs := make([]string, 0, 2*len(olds))
		for _, old := range olds {
			pairs = append(pairs, old, names[old])
		}
		v.publicNames = strings.NewReplacer(pairs...)
	})
	return v.publicNames
}

func geographyPrefixOf(key string) string {
	for _, prefix := range geographyPrefixes {
		if strings.HasPrefix(key, prefix) {
			return prefix
		}
	}
	return ""
}
