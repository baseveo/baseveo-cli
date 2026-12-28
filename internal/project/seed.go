package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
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
	Email        string         `yaml:"email"`
	UserMetadata map[string]any `yaml:"user_metadata,omitempty"`
	AppMetadata  map[string]any `yaml:"app_metadata,omitempty"`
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
