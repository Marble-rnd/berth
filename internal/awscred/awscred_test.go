package awscred

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func expiring() aws.Credentials {
	return aws.Credentials{AccessKeyID: "AKIAEXPIRING", SecretAccessKey: "s", SessionToken: "t", CanExpire: true, Expires: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
}
func static() aws.Credentials {
	return aws.Credentials{AccessKeyID: "AKIASTATIC", SecretAccessKey: "s"}
}

// profiles maps profile name -> credentials; a missing name is a profile that does not exist
func opts(e map[string]string, profiles map[string]aws.Credentials) Options {
	return Options{
		Getenv:        env(e),
		ProfileExists: func(_ context.Context, n string) bool { _, ok := profiles[n]; return ok },
		ProfileCreds: func(_ context.Context, n string) (aws.Credentials, error) {
			c, ok := profiles[n]
			if !ok {
				return aws.Credentials{}, errors.New("no such profile")
			}
			return c, nil
		},
	}
}

func TestPriorityOrder(t *testing.T) {
	ctx := context.Background()
	profiles := map[string]aws.Credentials{"fake": expiring(), "static": static(), "default": static()}

	// 1: the flag beats $AWS_PROFILE and environment keys
	o := opts(map[string]string{"AWS_PROFILE": "static", "AWS_ACCESS_KEY_ID": "AKIAENV", "AWS_SECRET_ACCESS_KEY": "x"}, profiles)
	o.FlagProfile = "fake"
	r, err := Resolve(ctx, o)
	if err != nil || r.Profile != "fake" || !strings.Contains(r.From, "--aws-profile") || r.Expires == nil {
		t.Fatalf("flag: %+v %v", r, err)
	}
	// 2: $AWS_PROFILE beats environment keys
	o = opts(map[string]string{"AWS_PROFILE": "fake", "AWS_ACCESS_KEY_ID": "AKIAENV", "AWS_SECRET_ACCESS_KEY": "x"}, profiles)
	if r, err = Resolve(ctx, o); err != nil || r.Profile != "fake" || !strings.Contains(r.From, "$AWS_PROFILE") {
		t.Fatalf("AWS_PROFILE: %+v %v", r, err)
	}
	// 3: environment keys with a token are accepted, with a warning, and cannot be refreshed
	var said []string
	o = opts(map[string]string{"AWS_ACCESS_KEY_ID": "ASIA", "AWS_SECRET_ACCESS_KEY": "x", "AWS_SESSION_TOKEN": "t"}, profiles)
	o.Say = func(s string) { said = append(said, s) }
	if r, err = Resolve(ctx, o); err != nil || r.Profile != "" || len(said) != 1 || !strings.Contains(said[0], "cannot be refreshed") {
		t.Fatalf("temp env: %+v %v %v", r, err, said)
	}
	// 4: environment keys without a token are refused unless allowed
	o = opts(map[string]string{"AWS_ACCESS_KEY_ID": "AKIA", "AWS_SECRET_ACCESS_KEY": "x"}, profiles)
	if _, err = Resolve(ctx, o); !errors.Is(err, ErrRefused) {
		t.Fatalf("static env must be refused: %v", err)
	}
	o.AllowStatic = true
	if r, err = Resolve(ctx, o); err != nil || !strings.Contains(r.From, "static") {
		t.Fatalf("allowed static env: %+v %v", r, err)
	}
}

func TestStaticProfilesAndDefault(t *testing.T) {
	ctx := context.Background()
	profiles := map[string]aws.Credentials{"static": static(), "default": static()}
	// a static profile is refused unless allowed
	o := opts(map[string]string{"AWS_PROFILE": "static"}, profiles)
	if _, err := Resolve(ctx, o); !errors.Is(err, ErrRefused) {
		t.Fatalf("static profile: %v", err)
	}
	// 5: with nothing else set, the default profile is used, and it follows the same rule
	o = opts(nil, profiles)
	if _, err := Resolve(ctx, o); !errors.Is(err, ErrRefused) {
		t.Fatalf("default profile (static): %v", err)
	}
	o.AllowStatic = true
	if r, err := Resolve(ctx, o); err != nil || r.Profile != "default" {
		t.Fatalf("default allowed: %+v %v", r, err)
	}
	// the default profile is not consulted when environment keys exist
	o = opts(map[string]string{"AWS_ACCESS_KEY_ID": "ASIA", "AWS_SECRET_ACCESS_KEY": "x", "AWS_SESSION_TOKEN": "t"}, map[string]aws.Credentials{"default": expiring()})
	if r, _ := Resolve(ctx, o); r == nil || r.Profile != "" {
		t.Fatalf("env keys must win over the default profile: %+v", r)
	}
}

func TestNothingAndIgnoredDefaultProfileVar(t *testing.T) {
	ctx := context.Background()
	// $AWS_DEFAULT_PROFILE is ignored even when it names a usable profile
	o := opts(map[string]string{"AWS_DEFAULT_PROFILE": "admin"}, map[string]aws.Credentials{"admin": expiring()})
	if _, err := Resolve(ctx, o); !errors.Is(err, ErrNone) {
		t.Fatalf("AWS_DEFAULT_PROFILE must be ignored: %v", err)
	}
	// a profile that yields no credentials says how to log in
	o = opts(map[string]string{"AWS_PROFILE": "expired"}, map[string]aws.Credentials{})
	if _, err := Resolve(ctx, o); err == nil || !strings.Contains(err.Error(), "aws sso login --profile expired") {
		t.Fatalf("message: %v", err)
	}
}

func TestDocumentShape(t *testing.T) {
	o := opts(map[string]string{"AWS_PROFILE": "fake"}, map[string]aws.Credentials{"fake": expiring()})
	r, _ := Resolve(context.Background(), o)
	s := string(r.JSON)
	for _, want := range []string{`"Version":1`, `"AccessKeyId":"AKIAEXPIRING"`, `"SessionToken":"t"`, `"Expiration":"2026-12-17T12:00:00Z"`} {
		if !strings.Contains(s, want) {
			t.Errorf("credential_process JSON lacks %s: %s", want, s)
		}
	}
}
