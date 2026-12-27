package cloudauth

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"golang.org/x/oauth2"
	"k8s.io/client-go/rest"
)

const (
	// eksTokenPrefix marks a bearer token as a presigned STS URL for the
	// aws-iam-authenticator webhook built into EKS.
	eksTokenPrefix = "k8s-aws-v1."
	// eksClusterIDHeader binds the presigned URL to one cluster, so a token
	// minted for one cluster cannot be replayed against another.
	eksClusterIDHeader = "x-k8s-aws-id"
	// eksPresignExpiresSeconds is the X-Amz-Expires value every EKS token
	// client signs. EKS ignores it and accepts the URL for eksTokenLifetime
	// after X-Amz-Date.
	eksPresignExpiresSeconds = "60"
	// eksTokenLifetime is how long EKS accepts a token after it is signed.
	eksTokenLifetime = 15 * time.Minute
	// awsCredentialCheckTimeout bounds the credential retrieval done at
	// setup, which may walk the whole default chain (including instance
	// metadata probes that time out off EC2) or call STS AssumeRole.
	awsCredentialCheckTimeout = 15 * time.Second
)

var (
	eksClusterIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,99}$`)
	// URL parsing can discard empty query, fragment and port delimiters.
	eksOriginPattern = regexp.MustCompile(`^[^:]+://[a-zA-Z0-9.-]+(:443)?/?$`)
)

// MintEKSToken returns one bearer token for an EKS cluster name or Outposts
// cluster ID. It uses cfg.Credentials and signs for cfg.Region, defaulting
// to the region in the cluster endpoint. The caller must verify the cluster
// identity and protect the token after issuance.
func MintEKSToken(ctx context.Context, cfg aws.Config, clusterID string, cluster *rest.Config) (*oauth2.Token, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !eksClusterIDPattern.MatchString(clusterID) {
		return nil, errInvalidEKSTokenRequest("Expected an EKS cluster name or Outposts cluster ID")
	}
	if cluster == nil {
		return nil, errInvalidEKSTokenRequest("Missing exec cluster information")
	}
	spec, err := bindEndpoint(cluster, Spec{Provider: ProviderEKS, EKS: EKSConfig{Region: cfg.Region}}, clusterHint{})
	if err != nil {
		return nil, errInvalidEKSTokenRequest("Expected a verified HTTPS EKS endpoint in the signing region without a proxy")
	}
	if cluster.ServerName != "" || !eksOriginPattern.MatchString(cluster.Host) {
		return nil, errInvalidEKSTokenRequest("Expected the original EKS server URL without a TLS name override")
	}
	if cfg.Credentials == nil {
		return nil, ErrAWSCredentialsUnavailable(errNoCredentialProvider, "[redacted]")
	}

	ctx, cancel := context.WithTimeout(ctx, awsCredentialCheckTimeout)
	defer cancel()
	creds, err := runBounded(ctx, cfg.Credentials.Retrieve)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || !creds.HasKeys() || creds.Expired() {
		return nil, ErrAWSCredentialsUnavailable(errors.New("The provider returned no usable credentials"), "[redacted]")
	}

	// Pin the checked credentials and exclude SDK debug logging and endpoint overrides.
	source := newEKSTokenSource(aws.Config{
		Region:      spec.EKS.Region,
		Credentials: credentials.StaticCredentialsProvider{Value: creds},
	}, clusterID)
	// Token() would replace the caller's context with a background deadline.
	token, err := requireAccessToken(source.mint(ctx, time.Now()))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, ErrMintEKSToken(errors.New("STS presigning failed"), "[redacted]")
	}
	return token, nil
}

// setupEKSTokenSource resolves AWS credentials for cfg through the AWS SDK
// default chain (plus an STS AssumeRole when cfg.RoleARN is set), verifies
// that they can be retrieved, and returns a token source that mints and
// refreshes EKS bearer tokens for cfg.ClusterID.
//
// It returns ErrAWSCredentialsUnavailable when no usable credentials are
// available to the process, and ErrEKSRegionUnresolved when no region is
// configured anywhere.
func setupEKSTokenSource(ctx context.Context, cfg EKSConfig) (oauth2.TokenSource, error) {
	awsCfg, err := loadAWSConfig(ctx, cfg)
	if err != nil {
		return nil, ErrAWSCredentialsUnavailable(err, cfg.ClusterID)
	}
	if awsCfg.Region == "" {
		return nil, ErrEKSRegionUnresolved(cfg.ClusterID)
	}
	if awsCfg.Credentials == nil {
		return nil, ErrAWSCredentialsUnavailable(errNoCredentialProvider, cfg.ClusterID)
	}

	checkCtx, cancel := context.WithTimeout(ctx, awsCredentialCheckTimeout)
	defer cancel()
	creds, err := awsCfg.Credentials.Retrieve(checkCtx)
	if err != nil {
		return nil, ErrAWSCredentialsUnavailable(err, cfg.ClusterID)
	}
	if !creds.HasKeys() || creds.Expired() {
		return nil, ErrAWSCredentialsUnavailable(errors.New("The provider returned no usable credentials"), cfg.ClusterID)
	}

	return newEKSTokenSource(awsCfg, cfg.ClusterID), nil
}

func newEKSTokenSource(awsCfg aws.Config, clusterID string) *cachingTokenSource {
	presignClient := sts.NewPresignClient(sts.NewFromConfig(awsCfg))
	return newCachingTokenSource(func(ctx context.Context, _ time.Time) (*oauth2.Token, error) {
		result, err := presignEKSToken(ctx, presignClient, clusterID)
		if err != nil {
			return nil, ErrMintEKSToken(err, clusterID)
		}
		expiry := result.signingTime.Add(eksTokenLifetime)
		if result.credentialExpiry != nil {
			if !result.credentialExpiry.After(time.Now()) {
				return nil, ErrAWSCredentialsUnavailable(errors.New("Temporary credentials expired during presigning"), clusterID)
			}
			if result.credentialExpiry.Before(expiry) {
				expiry = *result.credentialExpiry
			}
		}
		return &oauth2.Token{
			AccessToken: result.token,
			TokenType:   "Bearer",
			Expiry:      expiry,
		}, nil
	})
}

type eksPresignResult struct {
	token            string
	signingTime      time.Time
	credentialExpiry *time.Time
}

// presignEKSToken presigns an STS GetCallerIdentity GET request with the
// cluster ID header signed in, and encodes the URL as an EKS bearer token.
// Presigning is a local computation; it makes no network call unless the
// credentials themselves need refreshing.
func presignEKSToken(ctx context.Context, client *sts.PresignClient, clusterID string) (*eksPresignResult, error) {
	presigner := eksPresigner{clusterID: clusterID}
	request, err := client.PresignGetCallerIdentity(ctx, &sts.GetCallerIdentityInput{}, func(o *sts.PresignOptions) {
		presigner.base = o.Presigner
		o.Presigner = &presigner
	})
	if err != nil {
		return nil, err
	}
	result := &eksPresignResult{
		token: eksTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(request.URL)),
	}
	if presigner.signingTime == nil {
		return nil, errors.New("STS presigner did not provide a signing time")
	}
	result.signingTime = *presigner.signingTime
	result.credentialExpiry = presigner.credentialExpiry
	return result, nil
}

// eksPresigner adds the headers EKS token validation requires before
// delegating to the SDK's SigV4 presigner. The signer keeps x-k8s-aws-id as
// a signed header and hoists X-Amz-Expires into the query string.
type eksPresigner struct {
	base             sts.HTTPPresignerV4
	clusterID        string
	signingTime      *time.Time
	credentialExpiry *time.Time
}

func (p *eksPresigner) PresignHTTP(
	ctx context.Context, credentials aws.Credentials, r *http.Request,
	payloadHash string, service string, region string, signingTime time.Time,
	optFns ...func(*v4.SignerOptions),
) (string, http.Header, error) {
	r.Header.Set(eksClusterIDHeader, p.clusterID)
	r.Header.Set("X-Amz-Expires", eksPresignExpiresSeconds)
	signedAt := signingTime.UTC().Truncate(time.Second)
	p.signingTime = &signedAt
	if credentials.CanExpire {
		expiry := credentials.Expires
		p.credentialExpiry = &expiry
	}
	return p.base.PresignHTTP(ctx, credentials, r, payloadHash, service, region, signingTime, optFns...)
}

// loadAWSConfig builds the aws.Config for cfg: the SDK default chain,
// narrowed by the profile and region parsed from the exec stanza, with an
// AssumeRole provider layered on top when the stanza names a role.
func loadAWSConfig(ctx context.Context, cfg EKSConfig) (aws.Config, error) {
	var opts []func(*config.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, config.WithRegion(cfg.Region))
	}
	if cfg.Profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(cfg.Profile))
	}

	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, err
	}

	if cfg.RoleARN != "" {
		provider := stscreds.NewAssumeRoleProvider(sts.NewFromConfig(awsCfg), cfg.RoleARN,
			func(o *stscreds.AssumeRoleOptions) {
				if cfg.RoleSessionName != "" {
					o.RoleSessionName = cfg.RoleSessionName
				}
				if cfg.ExternalID != "" {
					o.ExternalID = aws.String(cfg.ExternalID)
				}
			})
		awsCfg.Credentials = aws.NewCredentialsCache(provider)
	}
	return awsCfg, nil
}
