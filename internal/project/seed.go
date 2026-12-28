package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits of Auth on the metadata of a user, in compact JSON. Checked here too: db reset has
// already deleted the data when Auth answers.
const (
	maximumUserMetadataBytes = 1024
	// It counts the provider keys, which Auth writes itself.
	maximumAppMetadataBytes = 512
)

// SeedConfig describes the sample data of baseveo db reset, with baseveo/seed.sql.
type SeedConfig struct {
	Users []SeedUser `yaml:"users,omitempty"`
}

// SeedUser is a test user that baseveo db reset creates. They all have the password
// SEED_USERS_PASSWORD.
type SeedUser struct {
	Email        string   `yaml:"email"`
	UserMetadata Metadata `yaml:"user_metadata,omitempty"`
	AppMetadata  Metadata `yaml:"app_metadata,omitempty"`
}

// Metadata is a JSON object written in YAML.
type Metadata map[string]any

// UnmarshalYAML keeps the text of the dates: YAML has a type for them, and JSON does not, so
// 2000-01-31 would become 2000-01-31T00:00:00Z.
func (metadata *Metadata) UnmarshalYAML(node *yaml.Node) error {
	keepDates(node, map[*yaml.Node]bool{})
	return node.Decode((*map[string]any)(metadata))
}

// keepDates makes a string of every date under node. visited stops it on an alias that holds
// itself, which the decoder then refuses.
func keepDates(node *yaml.Node, visited map[*yaml.Node]bool) {
	if node == nil || visited[node] {
		return
	}
	visited[node] = true
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!timestamp" {
		node.Tag = "!!str"
	}
	keepDates(node.Alias, visited)
	for _, child := range node.Content {
		keepDates(child, visited)
	}
}

func (config SeedConfig) problems() []error {
	var problems []error
	entries := map[string]int{}
	for index, user := range config.Users {
		entry := index + 1
		report := func(problem error) {
			problems = append(problems, fmt.Errorf("seed.users, entry %d: %w", entry, problem))
		}
		if err := checkEmail(user.Email); err != nil {
			report(err)
		} else if first, taken := entries[strings.ToLower(user.Email)]; taken {
			report(fmt.Errorf("%s is already entry %d", user.Email, first))
		} else {
			entries[strings.ToLower(user.Email)] = entry
		}
		if err := checkMetadata("user_metadata", user.UserMetadata, maximumUserMetadataBytes); err != nil {
			report(err)
		}
		if err := checkAppMetadata(user.AppMetadata); err != nil {
			report(err)
		}
	}
	return problems
}

func checkEmail(email string) error {
	if email == "" {
		return errors.New("email is required")
	}
	if address, err := mail.ParseAddress(email); err != nil || address.Address != email {
		return fmt.Errorf("%q is not an email address", email)
	}
	return nil
}

func checkAppMetadata(metadata map[string]any) error {
	complete := map[string]any{"provider": "email", "providers": []string{"email"}}
	for key, value := range metadata {
		if key == "provider" || key == "providers" {
			return fmt.Errorf("app_metadata cannot have the key %s, which Auth keeps", key)
		}
		complete[key] = value
	}
	return checkMetadata("app_metadata", complete, maximumAppMetadataBytes)
}

func checkMetadata(field string, metadata map[string]any, maximum int) error {
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("%s cannot be written as JSON: %w", field, err)
	}
	if len(encoded) > maximum {
		return fmt.Errorf("%s takes %d bytes in JSON, over the limit of %d", field, len(encoded), maximum)
	}
	return nil
}
