package lock

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	ddbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	awsbase "github.com/hashicorp/aws-sdk-go-base/v2"
	"github.com/hashicorp/aws-sdk-go-base/v2/diag"
	"github.com/hashicorp/aws-sdk-go-base/v2/logging"
)

// s3Config is the configuration of the S3 backend, as saved by
// `terraform init`.
type s3Config struct {
	Bucket             string  `json:"bucket"`
	Key                string  `json:"key"`
	WorkspaceKeyPrefix *string `json:"workspace_key_prefix"`
	UseLockfile        bool    `json:"use_lockfile"`
	DynamoDBTable      string  `json:"dynamodb_table"`

	ACL            string `json:"acl"`
	Encrypt        bool   `json:"encrypt"`
	KMSKeyID       string `json:"kms_key_id"`
	SSECustomerKey string `json:"sse_customer_key"`
	SkipS3Checksum bool   `json:"skip_s3_checksum"`
	UsePathStyle   *bool  `json:"use_path_style"`
	ForcePathStyle bool   `json:"force_path_style"`

	Region                  string   `json:"region"`
	AccessKey               string   `json:"access_key"`
	SecretKey               string   `json:"secret_key"`
	Token                   string   `json:"token"`
	Profile                 string   `json:"profile"`
	SharedConfigFiles       []string `json:"shared_config_files"`
	SharedCredentialsFile   string   `json:"shared_credentials_file"`
	SharedCredentialsFiles  []string `json:"shared_credentials_files"`
	AllowedAccountIDs       []string `json:"allowed_account_ids"`
	ForbiddenAccountIDs     []string `json:"forbidden_account_ids"`
	SkipCredsValidation     bool     `json:"skip_credentials_validation"`
	SkipMetadataAPICheck    *bool    `json:"skip_metadata_api_check"`
	SkipRegionValidation    bool     `json:"skip_region_validation"`
	SkipRequestingAccountID bool     `json:"skip_requesting_account_id"`

	AssumeRole *struct {
		RoleARN           string            `json:"role_arn"`
		Duration          string            `json:"duration"`
		ExternalID        string            `json:"external_id"`
		Policy            string            `json:"policy"`
		PolicyARNs        []string          `json:"policy_arns"`
		SessionName       string            `json:"session_name"`
		SourceIdentity    string            `json:"source_identity"`
		Tags              map[string]string `json:"tags"`
		TransitiveTagKeys []string          `json:"transitive_tag_keys"`
	} `json:"assume_role"`

	AssumeRoleWithWebIdentity *struct {
		RoleARN              string   `json:"role_arn"`
		Duration             string   `json:"duration"`
		Policy               string   `json:"policy"`
		PolicyARNs           []string `json:"policy_arns"`
		SessionName          string   `json:"session_name"`
		WebIdentityToken     string   `json:"web_identity_token"`
		WebIdentityTokenFile string   `json:"web_identity_token_file"`
	} `json:"assume_role_with_web_identity"`

	Endpoints struct {
		DynamoDB string `json:"dynamodb"`
		IAM      string `json:"iam"`
		S3       string `json:"s3"`
		SSO      string `json:"sso"`
		STS      string `json:"sts"`
	} `json:"endpoints"`
	DynamoDBEndpoint               string `json:"dynamodb_endpoint"`
	IAMEndpoint                    string `json:"iam_endpoint"`
	Endpoint                       string `json:"endpoint"`
	STSEndpoint                    string `json:"sts_endpoint"`
	STSRegion                      string `json:"sts_region"`
	EC2MetadataServiceEndpoint     string `json:"ec2_metadata_service_endpoint"`
	EC2MetadataServiceEndpointMode string `json:"ec2_metadata_service_endpoint_mode"`

	CustomCABundle       string  `json:"custom_ca_bundle"`
	HTTPProxy            *string `json:"http_proxy"`
	HTTPSProxy           *string `json:"https_proxy"`
	NoProxy              string  `json:"no_proxy"`
	Insecure             bool    `json:"insecure"`
	MaxRetries           *int    `json:"max_retries"`
	RetryMode            string  `json:"retry_mode"`
	UseDualStackEndpoint *bool   `json:"use_dualstack_endpoint"`
	UseFIPSEndpoint      *bool   `json:"use_fips_endpoint"`
}

// parseS3Config rejects settings it does not know. Ignoring one could lock
// the wrong object, or use the wrong credentials.
func parseS3Config(src []byte) (*s3Config, error) {
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(src))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}

	// Terraform saves the settings that are not used as null.
	src, err := json.Marshal(dropNulls(raw))
	if err != nil {
		return nil, err
	}

	c := &s3Config{}
	dec = json.NewDecoder(bytes.NewReader(src))
	dec.DisallowUnknownFields()
	if err := dec.Decode(c); err != nil {
		return nil, err
	}

	if c.Bucket == "" || c.Key == "" {
		return nil, errors.New("no bucket or key")
	}
	return c, nil
}

func dropNulls(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		if child, ok := v.(map[string]any); ok {
			out[k] = dropNulls(child)
		} else if v != nil {
			out[k] = v
		}
	}
	return out
}

// envBool reads a boolean environment variable. Anything other than true
// counts as false, as Terraform leaves the setting off then.
func envBool(v *bool, name string) bool {
	if v != nil {
		return *v
	}
	return strings.EqualFold(os.Getenv(name), "true")
}

func parseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

func (c *s3Config) awsConfig() (*awsbase.Config, error) {
	cfg := &awsbase.Config{
		AccessKey:                      c.AccessKey,
		SecretKey:                      c.SecretKey,
		Token:                          c.Token,
		Profile:                        c.Profile,
		Region:                         c.Region,
		SharedConfigFiles:              c.SharedConfigFiles,
		SharedCredentialsFiles:         c.SharedCredentialsFiles,
		AllowedAccountIds:              c.AllowedAccountIDs,
		ForbiddenAccountIds:            c.ForbiddenAccountIDs,
		SkipCredsValidation:            c.SkipCredsValidation,
		SkipRequestingAccountId:        c.SkipRequestingAccountID,
		IamEndpoint:                    cmp.Or(c.Endpoints.IAM, c.IAMEndpoint, os.Getenv("AWS_ENDPOINT_URL_IAM"), os.Getenv("AWS_IAM_ENDPOINT")),
		SsoEndpoint:                    cmp.Or(c.Endpoints.SSO, os.Getenv("AWS_ENDPOINT_URL_SSO")),
		StsEndpoint:                    cmp.Or(c.Endpoints.STS, c.STSEndpoint, os.Getenv("AWS_ENDPOINT_URL_STS"), os.Getenv("AWS_STS_ENDPOINT")),
		StsRegion:                      c.STSRegion,
		EC2MetadataServiceEndpoint:     cmp.Or(c.EC2MetadataServiceEndpoint, os.Getenv("AWS_EC2_METADATA_SERVICE_ENDPOINT"), os.Getenv("AWS_METADATA_URL")),
		EC2MetadataServiceEndpointMode: cmp.Or(c.EC2MetadataServiceEndpointMode, os.Getenv("AWS_EC2_METADATA_SERVICE_ENDPOINT_MODE")),
		CustomCABundle:                 cmp.Or(c.CustomCABundle, os.Getenv("AWS_CA_BUNDLE")),
		HTTPProxy:                      c.HTTPProxy,
		HTTPSProxy:                     c.HTTPSProxy,
		HTTPProxyMode:                  awsbase.HTTPProxyModeLegacy,
		NoProxy:                        c.NoProxy,
		Insecure:                       c.Insecure,
		MaxRetries:                     5,
		RetryMode:                      aws.RetryMode(cmp.Or(c.RetryMode, os.Getenv("AWS_RETRY_MODE"))),
		UseDualStackEndpoint:           envBool(c.UseDualStackEndpoint, "AWS_USE_DUALSTACK_ENDPOINT"),
		UseFIPSEndpoint:                envBool(c.UseFIPSEndpoint, "AWS_USE_FIPS_ENDPOINT"),
		CallerName:                     "tfsted",
		UserAgent:                      awsbase.UserAgentProducts{{Name: "tfsted"}},
		Logger:                         logging.NullLogger{},
	}

	if c.MaxRetries != nil {
		cfg.MaxRetries = *c.MaxRetries
	}

	if len(cfg.SharedCredentialsFiles) == 0 {
		if file := cmp.Or(os.Getenv("AWS_SHARED_CREDENTIALS_FILE"), c.SharedCredentialsFile); file != "" {
			cfg.SharedCredentialsFiles = []string{file}
		}
	}
	if file := os.Getenv("AWS_SHARED_CONFIG_FILE"); len(cfg.SharedConfigFiles) == 0 && file != "" {
		cfg.SharedConfigFiles = []string{file}
	}

	if skip := c.SkipMetadataAPICheck; skip != nil {
		cfg.EC2MetadataServiceEnableState = imds.ClientEnabled
		if *skip {
			cfg.EC2MetadataServiceEnableState = imds.ClientDisabled
		}
	}

	if r := c.AssumeRole; r != nil {
		d, err := parseDuration(r.Duration)
		if err != nil {
			return nil, fmt.Errorf("assume_role: %w", err)
		}
		cfg.AssumeRole = []awsbase.AssumeRole{{
			RoleARN:           r.RoleARN,
			Duration:          d,
			ExternalID:        r.ExternalID,
			Policy:            strings.TrimSpace(r.Policy),
			PolicyARNs:        r.PolicyARNs,
			SessionName:       r.SessionName,
			SourceIdentity:    r.SourceIdentity,
			Tags:              r.Tags,
			TransitiveTagKeys: r.TransitiveTagKeys,
		}}
	}

	if r := c.AssumeRoleWithWebIdentity; r != nil {
		d, err := parseDuration(r.Duration)
		if err != nil {
			return nil, fmt.Errorf("assume_role_with_web_identity: %w", err)
		}
		cfg.AssumeRoleWithWebIdentity = &awsbase.AssumeRoleWithWebIdentity{
			RoleARN:              r.RoleARN,
			Duration:             d,
			Policy:               strings.TrimSpace(r.Policy),
			PolicyARNs:           r.PolicyARNs,
			SessionName:          r.SessionName,
			WebIdentityToken:     r.WebIdentityToken,
			WebIdentityTokenFile: r.WebIdentityTokenFile,
		}
	}

	return cfg, nil
}

type s3Backend struct {
	config *s3Config
	key    string // of the state
	sseKey []byte
	s3     *s3.Client
	ddb    *dynamodb.Client
}

func newS3Backend(ctx context.Context, wd *workingDir) (backend, error) {
	c, err := parseS3Config(wd.config)
	if err != nil {
		return nil, fmt.Errorf("s3 backend: %w", err)
	}

	if !c.UseLockfile && c.DynamoDBTable == "" {
		return nil, errors.New("s3 backend: locking is not enabled (set use_lockfile or dynamodb_table)")
	}

	b := &s3Backend{config: c, key: c.Key}
	if wd.workspace != defaultWorkspace {
		prefix := "env:"
		if c.WorkspaceKeyPrefix != nil {
			prefix = *c.WorkspaceKeyPrefix
		}
		b.key = path.Join(prefix, wd.workspace, c.Key)
	}

	if key := cmp.Or(c.SSECustomerKey, os.Getenv("AWS_SSE_CUSTOMER_KEY")); key != "" {
		if b.sseKey, err = base64.StdEncoding.DecodeString(key); err != nil {
			return nil, fmt.Errorf("s3 backend: sse_customer_key: %w", err)
		}
	}

	base, err := c.awsConfig()
	if err != nil {
		return nil, fmt.Errorf("s3 backend: %w", err)
	}

	ctx, awsCfg, diags := awsbase.GetAwsConfig(ctx, base)
	if err := diagsError(diags); err != nil {
		return nil, err
	}

	account, _, diags := awsbase.GetAwsAccountIDAndPartition(ctx, awsCfg, base)
	if err := diagsError(diags); err != nil {
		return nil, err
	}
	if err := base.VerifyAccountIDAllowed(account); err != nil {
		return nil, err
	}

	b.s3 = s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if url := cmp.Or(c.Endpoints.S3, c.Endpoint, os.Getenv("AWS_ENDPOINT_URL_S3"), os.Getenv("AWS_S3_ENDPOINT")); url != "" {
			o.BaseEndpoint = &url
		}
		o.UsePathStyle = c.ForcePathStyle
		if c.UsePathStyle != nil {
			o.UsePathStyle = *c.UsePathStyle
		}
		if c.SkipS3Checksum {
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		}
	})

	b.ddb = dynamodb.NewFromConfig(awsCfg, func(o *dynamodb.Options) {
		if url := cmp.Or(c.Endpoints.DynamoDB, c.DynamoDBEndpoint, os.Getenv("AWS_ENDPOINT_URL_DYNAMODB"), os.Getenv("AWS_DYNAMODB_ENDPOINT")); url != "" {
			o.BaseEndpoint = &url
		}
	})

	return b, nil
}

func diagsError(diags diag.Diagnostics) error {
	var errs []error
	for _, d := range diags {
		if d.Severity() == diag.SeverityError {
			errs = append(errs, fmt.Errorf("%s: %s", d.Summary(), d.Detail()))
		}
	}
	return errors.Join(errs...)
}

func (b *s3Backend) path() string {
	return b.config.Bucket + "/" + b.key
}

func (b *s3Backend) url() string {
	return "s3://" + b.path()
}

func (b *s3Backend) lockKey() *string {
	return aws.String(b.key + ".tflock")
}

// lock takes every lock that the configuration enables, as Terraform does.
func (b *s3Backend) lock(ctx context.Context, i *info) error {
	body, err := json.Marshal(i)
	if err != nil {
		return err
	}

	if b.config.UseLockfile {
		if err := b.lockFile(ctx, i, body); err != nil {
			return err
		}
	}

	if b.config.DynamoDBTable != "" {
		if err := b.lockTable(ctx, i, body); err != nil {
			if b.config.UseLockfile {
				_, delErr := b.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.config.Bucket, Key: b.lockKey()})
				if delErr != nil {
					err = errors.Join(err, fmt.Errorf("the lock file s3://%s/%s is left behind: %w", b.config.Bucket, *b.lockKey(), delErr))
				}
			}
			return err
		}
	}

	return nil
}

func (b *s3Backend) lockFile(ctx context.Context, i *info, body []byte) error {
	in := &s3.PutObjectInput{
		Bucket:      &b.config.Bucket,
		Key:         b.lockKey(),
		Body:        bytes.NewReader(body),
		ContentType: aws.String("application/json"),
		IfNoneMatch: aws.String("*"),
		ACL:         s3types.ObjectCannedACL(b.config.ACL),
	}

	if !b.config.SkipS3Checksum {
		in.ChecksumAlgorithm = s3types.ChecksumAlgorithmSha256
	}

	if b.config.Encrypt {
		switch {
		case b.config.KMSKeyID != "":
			in.ServerSideEncryption = s3types.ServerSideEncryptionAwsKms
			in.SSEKMSKeyId = &b.config.KMSKeyID
		case b.sseKey != nil:
			in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = b.customerKey()
		default:
			in.ServerSideEncryption = s3types.ServerSideEncryptionAes256
		}
	}

	_, err := b.s3.PutObject(ctx, in)

	if apiErr, ok := errors.AsType[smithy.APIError](err); ok && apiErr.ErrorCode() == "PreconditionFailed" {
		holder, err := b.readLockFile(ctx)
		if err != nil {
			return fmt.Errorf("the state is already locked, but the lock cannot be read: %w", err)
		}
		return i.checkHolder(holder)
	}

	if err != nil {
		return fmt.Errorf("lock file s3://%s/%s: %w", b.config.Bucket, *b.lockKey(), err)
	}
	return nil
}

func (b *s3Backend) readLockFile(ctx context.Context) ([]byte, error) {
	in := &s3.GetObjectInput{Bucket: &b.config.Bucket, Key: b.lockKey()}
	if b.config.Encrypt && b.config.KMSKeyID == "" && b.sseKey != nil {
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = b.customerKey()
	}

	out, err := b.s3.GetObject(ctx, in)
	if err != nil {
		return nil, err
	}
	defer out.Body.Close() //nolint:errcheck // only read

	return io.ReadAll(out.Body)
}

func (b *s3Backend) customerKey() (algorithm, key, keyMD5 *string) {
	sum := md5.Sum(b.sseKey) // S3 asks for MD5 to detect a garbled key
	return aws.String("AES256"),
		aws.String(base64.StdEncoding.EncodeToString(b.sseKey)),
		aws.String(base64.StdEncoding.EncodeToString(sum[:]))
}

func (b *s3Backend) lockTable(ctx context.Context, i *info, body []byte) error {
	_, err := b.ddb.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: &b.config.DynamoDBTable,
		Item: map[string]ddbtypes.AttributeValue{
			"LockID": &ddbtypes.AttributeValueMemberS{Value: b.path()},
			"Info":   &ddbtypes.AttributeValueMemberS{Value: string(body)},
		},
		ConditionExpression:                 aws.String("attribute_not_exists(LockID)"),
		ReturnValuesOnConditionCheckFailure: ddbtypes.ReturnValuesOnConditionCheckFailureAllOld,
	})

	if failed, ok := errors.AsType[*ddbtypes.ConditionalCheckFailedException](err); ok {
		var holder string
		if v, ok := failed.Item["Info"].(*ddbtypes.AttributeValueMemberS); ok {
			holder = v.Value
		}
		return i.checkHolder([]byte(holder))
	}

	if err != nil {
		return fmt.Errorf("DynamoDB table %s: %w", b.config.DynamoDBTable, err)
	}
	return nil
}
