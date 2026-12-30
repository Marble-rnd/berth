package awscred

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Identity says whose credentials a document holds, in words for people: the AWS account and, for an assumed role, the role's name. It exists so that
// "which account does this lease act as?" is visible at start and on refresh: two profiles can look alike and belong to different accounts.
type Identity struct {
	Account string
	Role    string
}

// String is "account 261743656858, role Developer", or "" when the identity is not known.
func (i Identity) String() string {
	switch {
	case i.Account == "":
		return ""
	case i.Role == "":
		return "account " + i.Account
	}
	return "account " + i.Account + ", role " + i.Role
}

// IdentifyHook asks AWS who the credentials belong to (STS GetCallerIdentity). Tests replace it; it must not be used to decide anything: it is only
// for showing the person where the credentials lead. It returns the caller's ARN and account.
var IdentifyHook = func(ctx context.Context, c aws.Credentials) (arn, account string, err error) {
	client := sts.New(sts.Options{
		Region:      "us-east-1", // GetCallerIdentity answers in any region
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return c, nil }),
	})
	out, err := client.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", "", err
	}
	return aws.ToString(out.Arn), aws.ToString(out.Account), nil
}

// Identify reads a credential_process document (the JSON berth sends to a lease) and says whose it is. Best effort and quick: any problem, or no network,
// gives the zero Identity, never an error.
func Identify(ctx context.Context, docJSON []byte) Identity {
	var d processDoc
	if json.Unmarshal(docJSON, &d) != nil || d.AccessKeyID == "" {
		return Identity{}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	arn, account, err := IdentifyHook(ctx, aws.Credentials{AccessKeyID: d.AccessKeyID, SecretAccessKey: d.SecretAccessKey, SessionToken: d.SessionToken})
	if err != nil {
		return Identity{}
	}
	return Identity{Account: account, Role: RoleFromARN(arn)}
}

// CredentialsFromDoc reads the credential_process document berth sends to a lease back into credentials, for calls berth makes with the lease's own session.
func CredentialsFromDoc(docJSON []byte) (aws.Credentials, error) {
	var d processDoc
	if err := json.Unmarshal(docJSON, &d); err != nil || d.AccessKeyID == "" {
		return aws.Credentials{}, errors.New("this lease has no usable AWS credentials")
	}
	return aws.Credentials{AccessKeyID: d.AccessKeyID, SecretAccessKey: d.SecretAccessKey, SessionToken: d.SessionToken}, nil
}

var ssoRole = regexp.MustCompile(`^AWSReservedSSO_(.+)_[0-9a-f]{16}$`)

// RoleFromARN names the role in an assumed-role ARN (arn:aws:sts::ACCOUNT:assumed-role/ROLE/SESSION). An IAM Identity Center role is stored as
// AWSReservedSSO_<permission set>_<hash>: the permission set name is what people know. Other ARNs (a user, the root) have no role.
func RoleFromARN(arn string) string {
	_, rest, ok := strings.Cut(arn, ":assumed-role/")
	if !ok {
		return ""
	}
	role, _, _ := strings.Cut(rest, "/")
	if m := ssoRole.FindStringSubmatch(role); m != nil {
		return m[1]
	}
	return role
}
