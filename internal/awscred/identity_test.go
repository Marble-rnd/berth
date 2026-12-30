package awscred

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func TestRoleFromARN(t *testing.T) {
	for arn, want := range map[string]string{
		"arn:aws:sts::261743656858:assumed-role/AWSReservedSSO_Developer_0123456789abcdef/vlad@example.com": "Developer",
		"arn:aws:sts::752782585369:assumed-role/AWSReservedSSO_AdministratorAccess_5d1023f58b5b348d/vlad":   "AdministratorAccess",
		"arn:aws:sts::123456789012:assumed-role/deploy-role/session-1":                                      "deploy-role",
		"arn:aws:iam::123456789012:user/someone":                                                            "",
		"arn:aws:iam::123456789012:root":                                                                    "",
		"":                                                                                                  "",
	} {
		if got := RoleFromARN(arn); got != want {
			t.Errorf("RoleFromARN(%q) = %q, want %q", arn, got, want)
		}
	}
}

func TestIdentityText(t *testing.T) {
	for _, tc := range []struct {
		id   Identity
		want string
	}{
		{Identity{"261743656858", "Developer"}, "account 261743656858, role Developer"},
		{Identity{"261743656858", ""}, "account 261743656858"},
		{Identity{}, ""},
	} {
		if got := tc.id.String(); got != tc.want {
			t.Errorf("%+v = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestIdentifyUsesTheDocumentAndNeverFails(t *testing.T) {
	old := IdentifyHook
	defer func() { IdentifyHook = old }()
	var seen aws.Credentials
	IdentifyHook = func(_ context.Context, c aws.Credentials) (string, string, error) {
		seen = c
		return "arn:aws:sts::261743656858:assumed-role/AWSReservedSSO_Developer_0123456789abcdef/me", "261743656858", nil
	}
	b, _ := doc(aws.Credentials{AccessKeyID: "AKIAX", SecretAccessKey: "secret", SessionToken: "tok", CanExpire: true, Expires: time.Now().Add(time.Hour)})
	id := Identify(context.Background(), b)
	if id.Account != "261743656858" || id.Role != "Developer" || seen.AccessKeyID != "AKIAX" || seen.SessionToken != "tok" {
		t.Fatalf("identity %+v from credentials %+v", id, seen)
	}

	IdentifyHook = func(context.Context, aws.Credentials) (string, string, error) { return "", "", errors.New("offline") }
	if got := Identify(context.Background(), b); got != (Identity{}) {
		t.Fatalf("a failing lookup must give the zero identity, got %+v", got)
	}
	if got := Identify(context.Background(), []byte("not json")); got != (Identity{}) {
		t.Fatalf("a bad document must give the zero identity, got %+v", got)
	}
}
