// Package auth creates users through the administration routes of the auth service.
package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/baseveo/baseveo-cli/internal/functions"
)

// Client calls the administration routes through the gateway, with the service_role key.
type Client struct {
	url  string
	key  string
	http *http.Client
}

// NewClient returns a client that follows no redirect: one could take the key elsewhere.
func NewClient(address, key string) Client {
	return Client{url: address, key: key, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// RefusedError is an answer of Auth that refuses. It never holds what was sent.
type RefusedError struct {
	Status int
	Code   string `json:"error"`
	Reason string `json:"reason"`
}

func (refusal *RefusedError) Error() string {
	code, reason := functions.Printable(refusal.Code), functions.Printable(refusal.Reason)
	switch {
	case code == "":
		return fmt.Sprintf("auth answered with status %d", refusal.Status)
	case reason == "":
		return code
	}
	return fmt.Sprintf("%s (%s)", code, reason)
}

// User is a user to create. The metadata are JSON objects, nil for none.
type User struct {
	Email        string
	Password     string
	UserMetadata map[string]any
	AppMetadata  map[string]any
}

// CreatedUser is a user as Auth registered them.
type CreatedUser struct {
	ID string `json:"id"`
	// Email is in the form Auth keeps, which can differ from the one sent.
	Email string `json:"email"`
}

// CreateUser creates a user who can sign in at once.
func (client Client) CreateUser(ctx context.Context, user User) (CreatedUser, error) {
	var created CreatedUser
	credentials := map[string]string{"email": user.Email, "password": user.Password}
	if err := client.call(ctx, http.MethodPost, "", credentials, &created); err != nil {
		return CreatedUser{}, err
	}
	if created.ID == "" || created.Email == "" {
		return CreatedUser{}, errors.New("the answer of auth has no user ID or email")
	}
	metadata := map[string]any{}
	if len(user.UserMetadata) > 0 {
		metadata["user_metadata"] = user.UserMetadata
	}
	if len(user.AppMetadata) > 0 {
		metadata["app_metadata"] = user.AppMetadata
	}
	if len(metadata) == 0 {
		return created, nil
	}
	return created, client.call(ctx, http.MethodPut, "/"+url.PathEscape(created.ID), metadata, nil)
}

func (client Client) call(ctx context.Context, method, path string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, method, client.url+"/auth/v1/admin/users"+path, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("apikey", client.key)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.http.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	content := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if response.StatusCode >= 300 {
		refusal := &RefusedError{}
		// Another program may answer at this address, with something else than JSON.
		if err := content.Decode(refusal); err != nil {
			refusal = &RefusedError{}
		}
		refusal.Status = response.StatusCode
		return refusal
	}
	if answer == nil {
		return nil
	}
	if err := content.Decode(answer); err != nil {
		return fmt.Errorf("read the answer of auth: %w", err)
	}
	return nil
}
