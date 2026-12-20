// Package awscred picks the AWS credentials a lease receives, in this order (first match wins):
//
//	1 --aws-profile   2 $AWS_PROFILE   3 environment keys with AWS_SESSION_TOKEN (temporary: warned, cannot be refreshed)
//	4 environment keys without a token (long-lived: refused unless AllowStatic)   5 the "default" profile (same rule as a profile)
//
// $AWS_DEFAULT_PROFILE is ignored. A profile must yield an expiring session (SSO, assume-role); one that does not is long-lived static keys.
package awscred

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
)

// Result is a credential_process document (a secret: never print it) and a description that is safe to print.
type Result struct {
	JSON    []byte
	From    string
	Profile string // profile used; empty for environment keys: those cannot be refreshed
	Expires *time.Time
}

type Options struct {
	FlagProfile string
	AllowStatic bool
	Getenv      func(string) string
	Say         func(string) // warnings, printed by the caller as "aws: ..."

	// injectable for tests; the defaults use the AWS SDK
	ProfileExists func(ctx context.Context, name string) bool
	ProfileCreds  func(ctx context.Context, name string) (aws.Credentials, error)
}

// ErrNone and ErrRefused let the caller continue without AWS credentials and say why.
var (
	ErrNone    = errors.New("no credential source (set --aws-profile or AWS_PROFILE, after: aws sso login)")
	ErrRefused = errors.New("refused")
)

type processDoc struct {
	Version         int    `json:"Version"`
	AccessKeyID     string `json:"AccessKeyId"`
	SecretAccessKey string `json:"SecretAccessKey"`
	SessionToken    string `json:"SessionToken,omitempty"`
	Expiration      string `json:"Expiration,omitempty"`
}

func doc(c aws.Credentials) ([]byte, *time.Time) {
	d := processDoc{Version: 1, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, SessionToken: c.SessionToken}
	var exp *time.Time
	if c.CanExpire {
		t := c.Expires.UTC()
		exp = &t
		d.Expiration = t.Format(time.RFC3339)
	}
	b, _ := json.Marshal(d)
	return b, exp
}

func Resolve(ctx context.Context, o Options) (*Result, error) {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Say == nil {
		o.Say = func(string) {}
	}
	if o.ProfileExists == nil {
		o.ProfileExists = sdkProfileExists
	}
	if o.ProfileCreds == nil {
		o.ProfileCreds = sdkProfileCreds
	}
	envKeys := o.Getenv("AWS_ACCESS_KEY_ID") != "" && o.Getenv("AWS_SECRET_ACCESS_KEY") != ""

	profile, row := "", ""
	switch {
	case o.FlagProfile != "":
		profile, row = o.FlagProfile, "--aws-profile"
	case o.Getenv("AWS_PROFILE") != "":
		profile, row = o.Getenv("AWS_PROFILE"), "$AWS_PROFILE"
	case !envKeys && o.ProfileExists(ctx, "default"):
		profile, row = "default", "the default profile"
	}

	if profile != "" {
		c, err := o.ProfileCreds(ctx, profile)
		if err != nil || c.AccessKeyID == "" {
			return nil, fmt.Errorf("profile '%s' (%s) gave no credentials (try: aws sso login --profile %s)", profile, row, profile)
		}
		if !c.CanExpire { // static keys: no expiry
			if !o.AllowStatic {
				return nil, fmt.Errorf("%w: profile '%s' (%s) is long-lived static keys (--allow-static to override)", ErrRefused, profile, row)
			}
			o.Say(fmt.Sprintf("WARNING: delivering long-lived static keys from profile '%s'", profile))
		}
		b, exp := doc(c)
		return &Result{JSON: b, From: fmt.Sprintf("profile %s (%s)", profile, row), Profile: profile, Expires: exp}, nil
	}

	if envKeys {
		c := aws.Credentials{
			AccessKeyID: o.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: o.Getenv("AWS_SECRET_ACCESS_KEY"), SessionToken: o.Getenv("AWS_SESSION_TOKEN"),
		}
		from := "environment keys with session token"
		if c.SessionToken != "" {
			o.Say("WARNING: temporary keys from the environment: expiry unknown, they cannot be refreshed")
		} else {
			if !o.AllowStatic {
				return nil, fmt.Errorf("%w: AWS_ACCESS_KEY_ID without a session token is a long-lived key (--allow-static to override)", ErrRefused)
			}
			o.Say("WARNING: delivering long-lived static keys from the environment")
			from = "environment keys (static)"
		}
		b, _ := doc(c)
		return &Result{JSON: b, From: from}, nil
	}
	return nil, ErrNone
}

// Refresh re-reads the profile a lease was started with. Environment keys cannot be refreshed.
func Refresh(ctx context.Context, profile string) ([]byte, *time.Time, error) {
	if profile == "" {
		return nil, nil, errors.New("this lease has no refreshable profile (environment keys, or no AWS)")
	}
	c, err := sdkProfileCreds(ctx, profile)
	if err != nil || c.AccessKeyID == "" {
		return nil, nil, fmt.Errorf("profile '%s' gave no credentials (try: aws sso login --profile %s)", profile, profile)
	}
	b, exp := doc(c)
	return b, exp, nil
}

func sdkProfileExists(ctx context.Context, name string) bool {
	_, err := config.LoadSharedConfigProfile(ctx, name)
	return err == nil
}

// sdkProfileCreds asks the SDK for one profile's credentials. The choice is explicit: ambient selectors (environment keys, AWS_PROFILE,
// AWS_DEFAULT_PROFILE) are hidden while it runs, because the SDK would let them override the profile.
func sdkProfileCreds(ctx context.Context, name string) (aws.Credentials, error) {
	hidden := map[string]string{}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"} {
		if v, ok := os.LookupEnv(k); ok {
			hidden[k] = v
			os.Unsetenv(k)
		}
	}
	defer func() {
		for k, v := range hidden {
			os.Setenv(k, v)
		}
	}()
	cfg, err := config.LoadDefaultConfig(ctx, config.WithSharedConfigProfile(name))
	if err != nil {
		return aws.Credentials{}, err
	}
	return cfg.Credentials.Retrieve(ctx)
}
