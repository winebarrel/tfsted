package lock_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/winebarrel/tfsted"
	"github.com/winebarrel/tfsted/lock"
)

// fakeAWS implements the conditional writes of S3 and DynamoDB that a lock
// is made of.
type fakeAWS struct {
	*httptest.Server
	mu      sync.Mutex
	objects map[string]string
	headers map[string]http.Header
	items   map[string]string

	assumed   string // the last request to assume a role
	denyTable bool
	denyS3    string // method that is not allowed
	// loseResponse fails the first write after it was stored.
	loseResponse bool
}

func newFakeAWS(t *testing.T) *fakeAWS {
	t.Helper()
	f := &fakeAWS{objects: map[string]string{}, headers: map[string]http.Header{}, items: map[string]string{}}
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)

	// Keep the settings of the person who runs the tests out.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "AWS_") || strings.HasPrefix(name, "TF_") {
			t.Setenv(name, "")
		}
	}
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)
	return f
}

func (f *fakeAWS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)

	if strings.HasPrefix(r.Header.Get("X-Amz-Target"), "DynamoDB_") {
		f.putItem(w, body)
		return
	}

	if r.Method == http.MethodPost {
		f.sts(w, string(body))
		return
	}

	if r.Method == f.denyS3 {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
		return
	}

	switch r.Method {
	case http.MethodPut:
		if _, ok := f.objects[r.URL.Path]; ok && r.Header.Get("If-None-Match") == "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, `<Error><Code>PreconditionFailed</Code></Error>`)
			return
		}
		f.objects[r.URL.Path] = string(body)
		f.headers[r.URL.Path] = r.Header
		if f.loseResponse {
			f.loseResponse = false
			w.WriteHeader(http.StatusInternalServerError)
		}
	case http.MethodGet:
		if key := f.headers[r.URL.Path].Get("X-Amz-Server-Side-Encryption-Customer-Key"); key != r.Header.Get("X-Amz-Server-Side-Encryption-Customer-Key") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, f.objects[r.URL.Path])
	case http.MethodDelete:
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeAWS) putItem(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.0")
	var in struct {
		TableName string
		Item      map[string]struct{ S string }
	}
	_ = json.Unmarshal(body, &in)
	key := in.TableName + ":" + in.Item["LockID"].S

	if f.denyTable {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"__type":"com.amazon.coral.service#AccessDeniedException","message":"denied"}`)
		return
	}
	if held, ok := f.items[key]; ok {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"__type": "com.amazonaws.dynamodb.v20120810#ConditionalCheckFailedException",
			"Item":   map[string]any{"Info": map[string]string{"S": held}},
		})
		return
	}
	f.items[key] = in.Item["Info"].S
	_, _ = io.WriteString(w, "{}")
}

func (f *fakeAWS) sts(w http.ResponseWriter, form string) {
	if strings.Contains(form, "Action=AssumeRole") {
		f.assumed = form
		action := "AssumeRole"
		if strings.Contains(form, "Action=AssumeRoleWithWebIdentity") {
			action = "AssumeRoleWithWebIdentity"
		}
		_, _ = fmt.Fprintf(w, `<%[1]sResponse><%[1]sResult><Credentials>
			<AccessKeyId>ASSUMED</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken>
			<Expiration>2100-01-01T00:00:00Z</Expiration></Credentials></%[1]sResult></%[1]sResponse>`, action)
		return
	}
	_, _ = io.WriteString(w, `<GetCallerIdentityResponse><GetCallerIdentityResult>
		<Arn>arn:aws:iam::123456789012:user/u</Arn><UserId>u</UserId><Account>123456789012</Account>
		</GetCallerIdentityResult></GetCallerIdentityResponse>`)
}

// initDir makes the files that `terraform init` leaves in a directory.
func (f *fakeAWS) initDir(t *testing.T, settings map[string]any) string {
	t.Helper()
	config := map[string]any{
		"bucket": "tfstate", "key": "prod/terraform.tfstate", "region": "us-east-1",
		"access_key": "a", "secret_key": "s",
		"skip_credentials_validation": true, "skip_requesting_account_id": true,
		"use_path_style": true,
		"endpoints":      map[string]any{"s3": f.URL, "dynamodb": f.URL, "sts": f.URL, "iam": nil},
		"assume_role":    nil,
	}
	maps.Copy(config, settings)

	dir := t.TempDir()
	writeBackend(t, dir, map[string]any{
		"version": 3, "terraform_version": "1.17.3",
		"backend": map[string]any{"type": "s3", "config": config},
	})
	return dir
}

func writeBackend(t *testing.T, dir string, v any) {
	t.Helper()
	src, err := json.Marshal(v)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".terraform"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".terraform", "terraform.tfstate"), src, 0o600))
}

func run(t *testing.T, dir string, args ...string) (string, string, error) {
	t.Helper()
	t.Chdir(dir)
	var cmd lock.Cmd
	parser, err := kong.New(&cmd)
	require.NoError(t, err)
	_, err = parser.Parse(args)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	err = cmd.Run(&tfsted.Context{Output: &stdout, ErrOutput: &stderr})
	return strings.TrimSpace(stdout.String()), stderr.String(), err
}

const lockFile = "/tfstate/prod/terraform.tfstate.tflock"

func TestLockFile(t *testing.T) {
	f := newFakeAWS(t)
	dir := f.initDir(t, map[string]any{"use_lockfile": true})

	id, stderr, err := run(t, dir)
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`, id)
	assert.Equal(t, "locked: s3://tfstate/prod/terraform.tfstate\nunlock with: terraform force-unlock "+id+"\n", stderr)

	var info map[string]string
	require.NoError(t, json.Unmarshal([]byte(f.objects[lockFile]), &info))
	assert.Equal(t, id, info["ID"])
	assert.Equal(t, "tfsted lock", info["Operation"])
	assert.Equal(t, "1.17.3", info["Version"])
	assert.Equal(t, "tfstate/prod/terraform.tfstate", info["Path"])
	assert.Contains(t, info["Who"], "@")
	assert.NotEmpty(t, info["Created"])
	assert.Empty(t, f.items)
}

func TestAlreadyLocked(t *testing.T) {
	for name, settings := range map[string]map[string]any{
		"lock file": {"use_lockfile": true},
		"table":     {"dynamodb_table": "locks"},
		"both":      {"use_lockfile": true, "dynamodb_table": "locks"},
		"customer key": {
			"use_lockfile": true, "encrypt": true, "sse_customer_key": "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAWS(t)
			dir := f.initDir(t, settings)
			id, _, err := run(t, dir, "--backend", "s3")
			require.NoError(t, err)
			objects, items := maps.Clone(f.objects), maps.Clone(f.items)

			out, _, err := run(t, dir)
			require.ErrorContains(t, err, "already locked")
			require.ErrorContains(t, err, id)
			require.ErrorContains(t, err, "tfsted lock")
			assert.Empty(t, out)
			assert.Equal(t, objects, f.objects)
			assert.Equal(t, items, f.items)
		})
	}
}

func TestTable(t *testing.T) {
	f := newFakeAWS(t)
	id, _, err := run(t, f.initDir(t, map[string]any{"dynamodb_table": "locks"}))
	require.NoError(t, err)
	assert.Contains(t, f.items["locks:tfstate/prod/terraform.tfstate"], id)
	assert.Empty(t, f.objects)
}

func TestBoth(t *testing.T) {
	f := newFakeAWS(t)
	dir := f.initDir(t, map[string]any{"use_lockfile": true, "dynamodb_table": "locks"})

	// The lock file must not stay behind when the table cannot be locked.
	f.denyTable = true
	_, _, err := run(t, dir)
	require.ErrorContains(t, err, "DynamoDB table locks")
	assert.Empty(t, f.objects)

	f.denyTable = false
	id, _, err := run(t, dir)
	require.NoError(t, err)
	assert.Contains(t, f.objects[lockFile], id)
	assert.Contains(t, f.items["locks:tfstate/prod/terraform.tfstate"], id)
}

func TestAccessDenied(t *testing.T) {
	both := map[string]any{"use_lockfile": true, "dynamodb_table": "locks"}

	t.Run("write", func(t *testing.T) {
		f := newFakeAWS(t)
		f.denyS3 = http.MethodPut
		_, _, err := run(t, f.initDir(t, both))
		require.ErrorContains(t, err, "lock file s3:/"+lockFile)
		require.ErrorContains(t, err, "AccessDenied")
		assert.Empty(t, f.items)
	})

	t.Run("read the holder", func(t *testing.T) {
		f := newFakeAWS(t)
		dir := f.initDir(t, both)
		_, _, err := run(t, dir)
		require.NoError(t, err)
		f.denyS3 = http.MethodGet
		_, _, err = run(t, dir)
		require.ErrorContains(t, err, "already locked, but the lock cannot be read")
	})

	// The person has to know that a lock file is left.
	t.Run("clean up", func(t *testing.T) {
		f := newFakeAWS(t)
		f.denyTable = true
		f.denyS3 = http.MethodDelete
		_, _, err := run(t, f.initDir(t, both))
		require.ErrorContains(t, err, "DynamoDB table locks")
		require.ErrorContains(t, err, "the lock file s3:/"+lockFile+" is left behind")
	})
}

func TestUnreadableHolder(t *testing.T) {
	f := newFakeAWS(t)
	f.objects[lockFile] = "x"
	_, _, err := run(t, f.initDir(t, map[string]any{"use_lockfile": true}))
	require.EqualError(t, err, "the state is already locked")
}

func TestLostResponse(t *testing.T) {
	f := newFakeAWS(t)
	f.loseResponse = true
	id, _, err := run(t, f.initDir(t, map[string]any{"use_lockfile": true}))
	require.NoError(t, err)
	assert.Contains(t, f.objects[lockFile], id)
}

func TestWorkspace(t *testing.T) {
	f := newFakeAWS(t)
	dir := f.initDir(t, map[string]any{"use_lockfile": true})
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".terraform", "environment"), []byte("dev"), 0o600))
	_, _, err := run(t, dir)
	require.NoError(t, err)
	assert.Contains(t, f.objects, "/tfstate/env:/dev/prod/terraform.tfstate.tflock")

	t.Setenv("TF_WORKSPACE", "stg")
	_, _, err = run(t, dir)
	require.NoError(t, err)
	assert.Contains(t, f.objects, "/tfstate/env:/stg/prod/terraform.tfstate.tflock")

	dir = f.initDir(t, map[string]any{"use_lockfile": true, "workspace_key_prefix": "ws"})
	_, _, err = run(t, dir)
	require.NoError(t, err)
	assert.Contains(t, f.objects, "/tfstate/ws/stg/prod/terraform.tfstate.tflock")
}

func TestDataDir(t *testing.T) {
	f := newFakeAWS(t)
	dir := f.initDir(t, map[string]any{"use_lockfile": true})
	t.Setenv("TF_DATA_DIR", filepath.Join(dir, ".terraform"))
	_, _, err := run(t, t.TempDir())
	require.NoError(t, err)
	assert.Contains(t, f.objects, lockFile)
}

func TestEncryption(t *testing.T) {
	const prefix = "X-Amz-Server-Side-Encryption"
	key := "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE="
	tests := []struct {
		name     string
		settings map[string]any
		want     map[string]string
	}{
		{"none", nil, map[string]string{prefix: ""}},
		{"AES256", map[string]any{"encrypt": true}, map[string]string{prefix: "AES256"}},
		{"KMS", map[string]any{"encrypt": true, "kms_key_id": "k"}, map[string]string{prefix: "aws:kms", prefix + "-Aws-Kms-Key-Id": "k"}},
		{"customer key", map[string]any{"encrypt": true, "sse_customer_key": key}, map[string]string{
			prefix: "", prefix + "-Customer-Key": key, prefix + "-Customer-Algorithm": "AES256",
			prefix + "-Customer-Key-Md5": "KYvwGXoFFJ42a2u2GDWhwQ==",
		}},
		{"ACL", map[string]any{"acl": "bucket-owner-full-control"}, map[string]string{"X-Amz-Acl": "bucket-owner-full-control"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAWS(t)
			settings := map[string]any{"use_lockfile": true}
			maps.Copy(settings, tt.settings)
			_, _, err := run(t, f.initDir(t, settings))
			require.NoError(t, err)
			for name, want := range tt.want {
				assert.Equal(t, want, f.headers[lockFile].Get(name), name)
			}
		})
	}
}

// Some services that are compatible with S3 do not support checksums.
func TestChecksum(t *testing.T) {
	const checksum = "X-Amz-Checksum-Sha256"
	f := newFakeAWS(t)
	_, _, err := run(t, f.initDir(t, map[string]any{"use_lockfile": true}))
	require.NoError(t, err)
	assert.NotEmpty(t, f.headers[lockFile].Get(checksum))

	f = newFakeAWS(t)
	_, _, err = run(t, f.initDir(t, map[string]any{
		"use_lockfile": true, "skip_s3_checksum": true, "skip_metadata_api_check": true, "skip_region_validation": true, "region": "auto",
	}))
	require.NoError(t, err)
	for name := range f.headers[lockFile] {
		assert.NotContains(t, name, "Checksum")
	}
}

func TestCredentials(t *testing.T) {
	usedKey := func(f *fakeAWS) string { return f.headers[lockFile].Get("Authorization") }

	t.Run("file", func(t *testing.T) {
		f := newFakeAWS(t)
		file := filepath.Join(t.TempDir(), "credentials")
		require.NoError(t, os.WriteFile(file, []byte("[p]\naws_access_key_id=FROMFILE\naws_secret_access_key=s\n"), 0o600))
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", file)
		_, _, err := run(t, f.initDir(t, map[string]any{
			"use_lockfile": true, "access_key": nil, "secret_key": nil, "profile": "p",
		}))
		require.NoError(t, err)
		assert.Contains(t, usedKey(f), "Credential=FROMFILE/")
	})

	t.Run("config file", func(t *testing.T) {
		f := newFakeAWS(t)
		file := filepath.Join(t.TempDir(), "config")
		require.NoError(t, os.WriteFile(file, []byte("[profile p]\naws_access_key_id=FROMCONFIG\naws_secret_access_key=s\n"), 0o600))
		t.Setenv("AWS_SHARED_CONFIG_FILE", file)
		_, _, err := run(t, f.initDir(t, map[string]any{
			"use_lockfile": true, "access_key": nil, "secret_key": nil, "profile": "p", "shared_credentials_files": []string{},
		}))
		require.NoError(t, err)
		assert.Contains(t, usedKey(f), "Credential=FROMCONFIG/")
	})

	t.Run("assume role", func(t *testing.T) {
		f := newFakeAWS(t)
		_, _, err := run(t, f.initDir(t, map[string]any{
			"use_lockfile": true,
			"assume_role": map[string]any{
				"role_arn": "arn:aws:iam::123456789012:role/r", "session_name": "sess", "duration": "30m", "external_id": "ext", "policy": nil,
			},
		}))
		require.NoError(t, err)
		assert.Contains(t, usedKey(f), "Credential=ASSUMED/")
		assert.Contains(t, f.assumed, "RoleSessionName=sess")
		assert.Contains(t, f.assumed, "DurationSeconds=1800")
		assert.Contains(t, f.assumed, "ExternalId=ext")
	})

	t.Run("web identity", func(t *testing.T) {
		f := newFakeAWS(t)
		_, _, err := run(t, f.initDir(t, map[string]any{
			"use_lockfile": true, "access_key": nil, "secret_key": nil,
			"assume_role_with_web_identity": map[string]any{
				"role_arn": "arn:aws:iam::123456789012:role/r", "session_name": "sess", "web_identity_token": "tok",
			},
		}))
		require.NoError(t, err)
		assert.Contains(t, usedKey(f), "Credential=ASSUMED/")
		assert.Contains(t, f.assumed, "WebIdentityToken=tok")
	})

	t.Run("forbidden account", func(t *testing.T) {
		f := newFakeAWS(t)
		_, _, err := run(t, f.initDir(t, map[string]any{
			"use_lockfile": true, "skip_requesting_account_id": false, "forbidden_account_ids": []string{"123456789012"},
		}))
		require.ErrorContains(t, err, "123456789012")
		assert.Empty(t, f.objects)
	})
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]any
		want     string
	}{
		{"locking is off", nil, "locking is not enabled"},
		{"unknown setting", map[string]any{"use_lockfile": true, "role_arn": "r"}, `unknown field "role_arn"`},
		{"no bucket", map[string]any{"use_lockfile": true, "bucket": nil}, "no bucket or key"},
		{"customer key", map[string]any{"use_lockfile": true, "sse_customer_key": "?"}, "sse_customer_key"},
		{"role duration", map[string]any{"use_lockfile": true, "assume_role": map[string]any{"role_arn": "r", "duration": "x"}}, "assume_role"},
		{"identity duration", map[string]any{"use_lockfile": true, "assume_role_with_web_identity": map[string]any{"role_arn": "r", "duration": "x"}}, "assume_role_with_web_identity"},
		{"profile", map[string]any{"use_lockfile": true, "access_key": nil, "secret_key": nil, "profile": "nope"}, "nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAWS(t)
			_, _, err := run(t, f.initDir(t, tt.settings))
			require.ErrorContains(t, err, tt.want)
			assert.Empty(t, f.objects)
		})
	}
}

func TestWorkingDirErrors(t *testing.T) {
	newFakeAWS(t)
	dir := t.TempDir()
	_, _, err := run(t, dir)
	require.ErrorContains(t, err, "terraform init")

	writeBackend(t, dir, map[string]any{"version": 3})
	_, _, err = run(t, dir)
	require.ErrorContains(t, err, "no backend")

	writeBackend(t, dir, "x")
	_, _, err = run(t, dir)
	require.Error(t, err)

	writeBackend(t, dir, map[string]any{"version": 3, "backend": map[string]any{"type": "gcs", "config": map[string]any{}}})
	err = (&lock.Cmd{Backend: "gcs"}).Run(&tfsted.Context{})
	require.ErrorContains(t, err, `the backend "gcs" is not supported (supported: s3)`)

	_, _, err = run(t, dir)
	require.ErrorContains(t, err, `uses the backend "gcs", not "s3"`)
}
