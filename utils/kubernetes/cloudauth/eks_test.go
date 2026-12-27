package cloudauth_test

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	mesherrors "github.com/meshery/meshkit/errors"
	"github.com/meshery/meshkit/utils/kubernetes/cloudauth"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/auth/exec"
)

const eksServer = "https://0123456789ABCDEF0123456789ABCDEF.gr7.us-west-2.eks.amazonaws.com"

func TestMintEKSToken(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("KUBERNETES_EXEC_INFO", `{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","spec":{"cluster":{"server":"`+eksServer+`"}}}`)
	_, cluster, err := exec.LoadExecCredentialFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		cfg := aws.Config{
			Credentials:  credentials.NewStaticCredentialsProvider("EXAMPLE", "secret", ""),
			BaseEndpoint: aws.String("https://override.invalid"),
		}
		var previous string
		for _, id := range []string{"Production_1-west", "a1234567-1234-1234-1234-123456789abc"} {
			token, err := cloudauth.MintEKSToken(t.Context(), cfg, id, cluster)
			if err != nil {
				t.Fatal(err)
			}
			if token.TokenType != "Bearer" || !token.Expiry.Equal(time.Now().Add(15*time.Minute)) {
				t.Fatal("expected a 15-minute bearer token")
			}
			if token.AccessToken == previous {
				t.Fatal("changing the cluster identifier did not change the signature")
			}
			previous = token.AccessToken
			query := eksTokenQuery(t, token.AccessToken)
			if query.Get("Action") != "GetCallerIdentity" || query.Get("X-Amz-Expires") != "60" ||
				query.Get("X-Amz-SignedHeaders") != "host;x-k8s-aws-id" || query.Get("X-Amz-Signature") == "" ||
				!strings.HasSuffix(query.Get("X-Amz-Credential"), "/us-west-2/sts/aws4_request") {
				t.Fatal("unexpected regional STS signature")
			}
		}
	})
}

func eksTokenQuery(t *testing.T, token string) url.Values {
	t.Helper()
	encoded, ok := strings.CutPrefix(token, "k8s-aws-v1.")
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if !ok || err != nil {
		t.Fatal("invalid EKS token encoding")
	}
	u, err := url.Parse(string(raw))
	if err != nil || u.Scheme != "https" || u.Host != "sts.us-west-2.amazonaws.com" {
		t.Fatal("unexpected STS endpoint")
	}
	return u.Query()
}

func TestMintEKSTokenRetrievesFreshTemporaryCredentials(t *testing.T) {
	expiry := time.Now().Add(5 * time.Minute)
	keys := []string{"FIRST", "SECOND"}
	var calls atomic.Int32
	cfg := aws.Config{Region: "us-west-2", Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		i := int(calls.Add(1)) - 1
		if i >= len(keys) {
			return aws.Credentials{}, errors.New("session ended")
		}
		return aws.Credentials{
			AccessKeyID: keys[i], SecretAccessKey: "secret", SessionToken: "session-" + keys[i],
			CanExpire: true, Expires: expiry,
		}, nil
	})}
	cluster := &rest.Config{Host: "https://0123456789ABCDEF0123456789ABCDEF.us-west-2.eks.global.api.aws:443/"}
	for i, key := range keys {
		token, err := cloudauth.MintEKSToken(t.Context(), cfg, "demo", cluster)
		if err != nil {
			t.Fatal(err)
		}
		query := eksTokenQuery(t, token.AccessToken)
		if int(calls.Load()) != i+1 || !token.Expiry.Equal(expiry) ||
			!strings.HasPrefix(query.Get("X-Amz-Credential"), key+"/") || query.Get("X-Amz-Security-Token") != "session-"+key {
			t.Fatal("expected one retrieval and a token signed with the current AWS session")
		}
	}
	token, err := cloudauth.MintEKSToken(t.Context(), cfg, "demo", cluster)
	if token != nil || mesherrors.GetCode(err) != cloudauth.ErrAWSCredentialsUnavailableCode || calls.Load() != 3 {
		t.Fatal("expected a credential error even while the previous token is unexpired")
	}
}

func TestMintEKSTokenValidatesBeforeRetrieval(t *testing.T) {
	var calls atomic.Int32
	provider := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		calls.Add(1)
		return aws.Credentials{}, errors.New("unexpected retrieval")
	})
	valid := &rest.Config{Host: eksServer}
	for _, tc := range []struct {
		name, id, region string
		cluster          *rest.Config
	}{
		{"missing cluster", "demo", "", nil},
		{"missing server", "demo", "", &rest.Config{}},
		{"missing ID", "", "", valid},
		{"blank ID", " ", "", valid},
		{"bad first character", "-demo", "", valid},
		{"too long", strings.Repeat("a", 101), "", valid},
		{"header injection", "demo\r\nX: sensitive", "", valid},
		{"mismatch", "demo", "us-east-1", valid},
		{"malformed", "demo", "", &rest.Config{Host: "https://sensitive%"}},
		{"untrusted", "demo", "", &rest.Config{Host: eksServer + ".attacker.invalid"}},
		{"STS", "demo", "", &rest.Config{Host: "https://sts.us-west-2.api.aws"}},
		{"EC2", "demo", "", &rest.Config{Host: "https://ec2.us-west-2.api.aws"}},
		{"unsupported global region", "demo", "", &rest.Config{Host: "https://ABCDEF0123456789.eu-west-1.eks.global.api.aws"}},
		{"plaintext", "demo", "", &rest.Config{Host: strings.Replace(eksServer, "https", "http", 1)}},
		{"userinfo", "demo", "", &rest.Config{Host: strings.Replace(eksServer, "://", "://user:sensitive@", 1)}},
		{"path", "demo", "", &rest.Config{Host: eksServer + "/sensitive"}},
		{"query", "demo", "", &rest.Config{Host: eksServer + "?token=sensitive"}},
		{"fragment", "demo", "", &rest.Config{Host: eksServer + "#sensitive"}},
		{"port", "demo", "", &rest.Config{Host: eksServer + ":8443"}},
		{"empty query", "demo", "", &rest.Config{Host: eksServer + "?"}},
		{"empty fragment", "demo", "", &rest.Config{Host: eksServer + "#"}},
		{"empty port", "demo", "", &rest.Config{Host: eksServer + ":"}},
		{"TLS disabled", "demo", "", &rest.Config{Host: eksServer, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}},
		{"TLS override", "demo", "", &rest.Config{Host: eksServer, TLSClientConfig: rest.TLSClientConfig{ServerName: "sensitive"}}},
		{"proxy", "demo", "", &rest.Config{Host: eksServer, Proxy: http.ProxyFromEnvironment}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := aws.Config{Region: tc.region, Credentials: provider}
			token, err := cloudauth.MintEKSToken(t.Context(), cfg, tc.id, tc.cluster)
			if token != nil || mesherrors.GetCode(err) != cloudauth.ErrInvalidEKSTokenRequestCode || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("expected a redacted validation error and no token")
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input reached the credential provider")
	}
}

func TestMintEKSTokenRejectsUnavailableCredentials(t *testing.T) {
	for name, provider := range map[string]aws.CredentialsProvider{
		"missing":   nil,
		"anonymous": aws.AnonymousCredentials{},
		"incomplete": aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "sensitive"}, nil
		}),
		"expired": credentials.StaticCredentialsProvider{Value: aws.Credentials{
			AccessKeyID: "sensitive", SecretAccessKey: "sensitive", CanExpire: true, Expires: time.Unix(1, 0),
		}},
		"provider failure": aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{}, errors.New("sensitive provider diagnostics")
		}),
	} {
		t.Run(name, func(t *testing.T) {
			cfg := aws.Config{Credentials: provider}
			token, err := cloudauth.MintEKSToken(t.Context(), cfg, "sensitive", &rest.Config{Host: eksServer})
			if token != nil || mesherrors.GetCode(err) != cloudauth.ErrAWSCredentialsUnavailableCode || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("expected a redacted credential error and no token")
			}
		})
	}
}

func TestMintEKSTokenCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cluster := &rest.Config{Host: eksServer}
		var calls atomic.Int32
		cfg := aws.Config{Credentials: aws.CredentialsProviderFunc(func(ctx context.Context) (aws.Credentials, error) {
			calls.Add(1)
			<-ctx.Done()
			return aws.Credentials{}, ctx.Err()
		})}
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errors.New("sensitive cancellation details"))
		token, err := cloudauth.MintEKSToken(ctx, cfg, "demo", cluster)
		if token != nil || err != context.Canceled || calls.Load() != 0 {
			t.Fatal("expected cancellation before retrieval")
		}
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		start := time.Now()
		token, err = cloudauth.MintEKSToken(ctx, cfg, "demo", cluster)
		if token != nil || err != context.DeadlineExceeded || calls.Load() != 1 || time.Since(start) != time.Second {
			t.Fatal("credential retrieval did not respect caller deadline")
		}
	})
}

func TestMintEKSTokenFractionalExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(500 * time.Millisecond)

		cfg := aws.Config{
			Credentials: credentials.NewStaticCredentialsProvider("EXAMPLE", "secret", ""),
		}

		token, err := cloudauth.MintEKSToken(
			t.Context(), cfg, "demo", &rest.Config{Host: eksServer},
		)
		if err != nil {
			t.Fatal(err)
		}

		query := eksTokenQuery(t, token.AccessToken)
		signed, err := time.Parse("20060102T150405Z", query.Get("X-Amz-Date"))
		if err != nil {
			t.Fatal(err)
		}

		if want := signed.Add(15 * time.Minute); !token.Expiry.Equal(want) {
			t.Fatalf("expiry = %v, want %v", token.Expiry, want)
		}
	})
}
