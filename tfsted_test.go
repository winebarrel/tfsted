package tfsted_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/winebarrel/tfsted"
)

const db = "aws_db_instance.main."

func fixture(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile("testdata/basic.tfstate")
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "f.tfstate")
	require.NoError(t, os.WriteFile(file, src, 0o600))
	return file
}

// run executes a command line, in which FILE is replaced by file.
func run(t *testing.T, file string, args ...string) (string, string, error) {
	t.Helper()
	var cli struct {
		Get    tfsted.GetCmd    `cmd:""`
		Set    tfsted.SetCmd    `cmd:""`
		Append tfsted.AppendCmd `cmd:""`
		Delete tfsted.DeleteCmd `cmd:""`
		Rename tfsted.RenameCmd `cmd:""`
	}
	parser, err := kong.New(&cli)
	require.NoError(t, err)

	args = append([]string{args[0], file}, args[1:]...)
	kctx, err := parser.Parse(args)
	require.NoError(t, err)

	var stdout, stderr bytes.Buffer
	err = kctx.Run(&tfsted.Context{Output: &stdout, ErrOutput: &stderr})
	return stdout.String(), stderr.String(), err
}

func read(t *testing.T, file string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	require.NoError(t, err)
	return string(src)
}

func backups(t *testing.T, file string) []string {
	t.Helper()
	names, err := filepath.Glob(file + ".*.backup")
	require.NoError(t, err)
	return names
}

func TestGet(t *testing.T) {
	tests := []struct{ path, want string }{
		{db + "engine_version", `"15.8"`},
		{db + "apply_immediately", `null`},
		{db + "tags.Name", `"db"`},
		{db + `tags["app.role"]`, `"x"`},
		{"aws_db_instance.replica", `{"allocated_storage":1.5,"apply_immediately":null,"engine_version":"14.1","tags":null}`},
		{"data.aws_ami.main.id", `"ami-data"`},
		{"aws_instance.web[0].ami", `"ami-0"`},
		{"aws_instance.web.2.ami", `"ami-2"`},
		{`aws_instance.app["a"].ami`, `"ami-a"`},
		{"aws_instance.app.a.ami", `"ami-a"`},
		{`aws_instance.app["b.c"].ami`, `"ami-bc"`},
		{"aws_instance.app", `{"a":{"ami":"ami-a"},"b.c":{"ami":"ami-bc"}}`},
		{"aws_instance.app.*", `{"a":{"ami":"ami-a"},"b.c":{"ami":"ami-bc"}}`},
		{"aws_instance.app.a", `{"ami":"ami-a"}`},
		{"aws_instance.web.*.ami", `{"0":"ami-0","2":"ami-2"}`},
		{"aws_instance.web[*].ami", `{"0":"ami-0","2":"ami-2"}`},
		{"aws_db_instance.*.engine_version", `{"main":"15.8","replica":"14.1"}`},
		{"aws_security_group.*.ingress.*.from_port", `{"sg":{"0":80,"1":443}}`},
		{"aws_security_group.sg.ingress.1.from_port", `443`},
		{`module.svc["api"].module.q.aws_sqs_queue.q.name`, `"api"`},
		{"module.svc.api.module.q.aws_sqs_queue.q.name", `"api"`},
		{"module.svc.*.module.q.aws_sqs_queue.q.name", `{"api":"api","batch":"batch"}`},
		{db + "tags.*", `{"Name":"db","app.role":"x"}`},
		{"aws_instance.app.a.*", `{"ami":"ami-a"}`},
		// A wildcard does not match "module" or "data".
		{"*.main.engine_version", `{"aws_db_instance":"15.8"}`},
		// null has nothing to match.
		{"aws_instance.web.*.sg_ids.*", `{"0":{"0":"sg-1","1":"sg-2","2":"sg-3"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			file := fixture(t)
			out, _, err := run(t, file, "get", tt.path)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, out)
			assert.Empty(t, backups(t, file))
		})
	}
}

func TestSet(t *testing.T) {
	tests := []struct {
		name string
		path string
		args []string
		want string
	}{
		{"null to bool", db + "apply_immediately", []string{"false"}, `false`},
		{"missing key", db + "foo", []string{"prod"}, `"prod"`},
		{"guess number", db + "foo", []string{"16.40"}, `16.40`},
		{"guess leading zero", db + "foo", []string{"012345678901"}, `"012345678901"`},
		{"guess list", db + "foo", []string{`["a"]`}, `["a"]`},
		{"guess quoted string", db + "foo", []string{`"16.4"`}, `"16.4"`},
		{"empty string", db + "foo", []string{""}, `""`},
		{"null", db + "foo", []string{"null"}, `null`},
		{"type string", db + "foo", []string{"-t", "string", "null"}, `"null"`},
		{"type number", db + "foo", []string{"--type=number", "1"}, `1`},
		{"type bool", db + "foo", []string{"--type=bool", "true"}, `true`},
		{"type json", db + "foo", []string{"--type=json", `{"b":1,"a":2}`}, `{"b":1,"a":2}`},
		{"follow string", db + "engine_version", []string{"--overwrite", "16.4"}, `"16.4"`},
		{"follow quoted string", db + "engine_version", []string{"--overwrite", `"16.4"`}, `"16.4"`},
		{"follow string with JSON", db + "policy", []string{"--overwrite", `{"a":2}`}, `"{\"a\":2}"`},
		{"follow number", db + "allocated_storage", []string{"--overwrite", "200"}, `200`},
		{"follow bool", db + "multi_az", []string{"--overwrite", "false"}, `false`},
		{"follow map", db + "tags", []string{"--overwrite", `{"A":"b"}`}, `{"A":"b"}`},
		{"follow list", "aws_instance.web.0.sg_ids", []string{"--overwrite", `["sg-9"]`}, `["sg-9"]`},
		{"type wins over existing", db + "engine_version", []string{"--overwrite", "--type=number", "16"}, `16`},
		{"overwrite with null", db + "engine_version", []string{"--overwrite", "null"}, `null`},
		{"map key", db + "tags.Env", []string{"prod"}, `"prod"`},
		{"create map", "aws_db_instance.replica.tags.Env", []string{"prod"}, `"prod"`},
		{"create nested maps", db + `foo.bar["0"]`, []string{"x"}, `"x"`},
		{"nested block", "aws_security_group.sg.ingress.0.to_port", []string{"80"}, `80`},
		{"list element", "aws_instance.web[0].sg_ids[1]", []string{"--overwrite", "sg-9"}, `"sg-9"`},
		{"wildcard", "aws_db_instance.*.apply_immediately", []string{"false"}, `{"main":false,"replica":false}`},
		{"wildcard in a map", db + "tags.*", []string{"--overwrite", "x"}, `{"Name":"x","app.role":"x"}`},
		{"wildcard skips null", "aws_instance.web.*.sg_ids.*", []string{"--overwrite", "sg-9"}, `{"0":{"0":"sg-9","1":"sg-9","2":"sg-9"}}`},
		{"wildcard creates maps", "aws_db_instance.*.tags.Env", []string{"prod"}, `{"main":"prod","replica":"prod"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			_, stderr, err := run(t, file, append([]string{"set", tt.path}, tt.args...)...)
			require.NoError(t, err)
			assert.Contains(t, stderr, "changed: ")

			out, _, err := run(t, file, "get", tt.path)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, out)

			assert.Contains(t, read(t, file), `"serial": 43,`)
			require.Len(t, backups(t, file), 1)
			assert.Equal(t, before, read(t, backups(t, file)[0]))
		})
	}
}

func TestAppend(t *testing.T) {
	tests := []struct {
		name string
		path string
		args []string
		want string
	}{
		{"existing", "aws_instance.web.0.sg_ids", []string{"sg-9"}, `["sg-1","sg-2","sg-3","sg-9"]`},
		{"null", "aws_instance.web.2.sg_ids", []string{"sg-9"}, `["sg-9"]`},
		{"missing key", "aws_instance.web.2.foo", []string{"sg-9"}, `["sg-9"]`},
		{"empty list", "aws_security_group.sg.ingress.1.ports", []string{"443"}, `[443]`},
		{"follow elements", "aws_security_group.sg.ingress.0.ports", []string{"443"}, `["80","443"]`},
		{"type", "aws_security_group.sg.egress", []string{"-t", "string", "443"}, `["443"]`},
		{"map element", "aws_security_group.sg.ingress", []string{`{"from_port":1}`}, `[{"from_port":80,"ports":["80"]},{"from_port":443,"ports":[]},{"from_port":1}]`},
		{"wildcard", "aws_instance.web.*.sg_ids", []string{"sg-9"}, `{"0":["sg-1","sg-2","sg-3","sg-9"],"2":["sg-9"]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			_, _, err := run(t, file, append([]string{"append", tt.path}, tt.args...)...)
			require.NoError(t, err)
			out, _, err := run(t, file, "get", tt.path)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, out)
		})
	}
}

func TestDelete(t *testing.T) {
	tests := []struct{ name, path, check, want string }{
		{"attribute becomes null", db + "engine_version", db + "engine_version", `null`},
		{"map key is removed", db + "tags.Name", db + "tags", `{"app.role":"x"}`},
		{"list element is removed", "aws_instance.web.0.sg_ids.0", "aws_instance.web.0.sg_ids", `["sg-2","sg-3"]`},
		{"all map keys", db + "tags.*", db + "tags", `{}`},
		{"all list elements", "aws_instance.web.0.sg_ids.*", "aws_instance.web.0.sg_ids", `[]`},
		{"wildcard", "aws_db_instance.*.engine_version", "aws_db_instance.*.engine_version", `{"main":null,"replica":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			_, _, err := run(t, file, "delete", tt.path)
			require.NoError(t, err)
			out, _, err := run(t, file, "get", tt.check)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, out)
		})
	}
}

func TestDeleteForce(t *testing.T) {
	const web = "aws_instance.web."
	tests := []struct {
		name string
		path string
		// want are the deleted paths.
		want []string
	}{
		{"value", db + "tags.Name", []string{db + "tags.Name"}},
		{"no key", db + "tags.Nope", nil},
		{"no attribute", db + "nope", nil},
		{"null attribute", db + "apply_immediately", nil},
		{"no map on the way", db + "nope.a.b", nil},
		{"null on the way", db + "timeouts.create", nil},
		{"wildcard below null", db + "timeouts.*", nil},
		{"wildcard below an empty list", "aws_security_group.sg.egress.*", nil},
		{"no list element", web + "0.sg_ids.9", nil},
		{"wildcard with a null", web + "*.sg_ids", []string{web[:len(web)-1] + "[0].sg_ids"}},
		{"wildcard with a missing map", "aws_db_instance.*.tags.Name", []string{db + "tags.Name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			_, stderr, err := run(t, file, "delete", "--force", tt.path)
			require.NoError(t, err)
			if tt.want == nil {
				assert.Equal(t, "no changes\n", stderr)
				assert.Equal(t, before, read(t, file))
				assert.Empty(t, backups(t, file))
				return
			}
			assert.Equal(t, len(tt.want), strings.Count(stderr, "changed: "))
			for _, path := range tt.want {
				assert.Contains(t, stderr, "changed: "+path+"\n")
			}
		})
	}
}

func TestDeleteForceNull(t *testing.T) {
	tests := []struct{ value, path, want string }{
		{`{"a":null,"b":1}`, "foo.a", `{"b":1}`},
		{`[null,1,null]`, "foo.*", `[]`},
		{`[null,1]`, "foo.0", `[1]`},
	}
	for _, tt := range tests {
		t.Run(tt.value+" "+tt.path, func(t *testing.T) {
			file := fixture(t)
			_, _, err := run(t, file, "set", db+"foo", tt.value)
			require.NoError(t, err)
			_, _, err = run(t, file, "delete", "--force", db+tt.path)
			require.NoError(t, err)
			out, _, err := run(t, file, "get", db+"foo")
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, out)
		})
	}
}

func TestRenameForce(t *testing.T) {
	tests := []struct {
		name string
		path string
		// want is the line of the rename, if any.
		want string
	}{
		{"key", db + "tags.Name", "renamed: " + db + "tags.Name -> " + db + "tags.x\n"},
		{"no key", db + "tags.Nope", ""},
		{"no map on the way", db + "nope.a.b", ""},
		{"null on the way", db + "timeouts.create", ""},
		{"no list element on the way", "aws_security_group.sg.ingress.9.ports", ""},
		{"wildcard with a missing map", "aws_db_instance.*.tags.Name", "renamed: " + db + "tags.Name -> " + db + "tags.x\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			_, stderr, err := run(t, file, "rename", "--force", tt.path, "x")
			require.NoError(t, err)
			if tt.want == "" {
				assert.Equal(t, "no changes\n", stderr)
				assert.Equal(t, before, read(t, file))
				assert.Empty(t, backups(t, file))
				return
			}
			assert.Equal(t, 1, strings.Count(stderr, "renamed: "))
			assert.Contains(t, stderr, tt.want)
		})
	}
}

func TestRename(t *testing.T) {
	const ingress = "aws_security_group.sg.ingress"
	tests := []struct {
		name  string
		args  []string
		check string
		want  string
	}{
		{"key", []string{db + "tags.Name", "name"}, db + "tags", `{"app.role":"x","name":"db"}`},
		{"key with a dot", []string{db + "tags.Name", "a.b"}, db + "tags", `{"a.b":"db","app.role":"x"}`},
		{"overwrite", []string{"--overwrite", db + "tags.Name", "app.role"}, db + "tags", `{"app.role":"db"}`},
		{"wildcard", []string{ingress + ".*.from_port", "port"}, ingress, `[{"port":80,"ports":["80"]},{"port":443,"ports":[]}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			_, _, err := run(t, file, append([]string{"rename"}, tt.args...)...)
			require.NoError(t, err)
			out, _, err := run(t, file, "get", tt.check)
			require.NoError(t, err)

			// The keys stay sorted, so the order matters too.
			var got bytes.Buffer
			require.NoError(t, json.Compact(&got, []byte(out)))
			assert.Equal(t, tt.want, got.String())
		})
	}
}

// As for set, null is no value: it can be overwritten, and it can be moved.
func TestRenameNull(t *testing.T) {
	file := fixture(t)
	_, _, err := run(t, file, "set", db+"tags.Null", "null")
	require.NoError(t, err)
	_, _, err = run(t, file, "rename", db+"tags.Null", "Nil")
	require.NoError(t, err)
	_, _, err = run(t, file, "rename", db+"tags.Name", "Nil")
	require.NoError(t, err)

	out, _, err := run(t, file, "get", db+"tags")
	require.NoError(t, err)
	assert.JSONEq(t, `{"Nil":"db","app.role":"x"}`, out)
}

func TestRenameOutput(t *testing.T) {
	const ingress = "aws_security_group.sg.ingress"
	tests := []struct {
		name       string
		args       []string
		want       []string
		overwrites string
	}{
		{"key", []string{db + "tags.Name", "a.b"}, []string{db + `tags.Name -> ` + db + `tags["a.b"]`}, ""},
		{"overwrite", []string{"--overwrite", db + `tags["app.role"]`, "Name"}, []string{db + `tags["app.role"] -> ` + db + `tags.Name`}, ` (overwrites "db")`},
		{"wildcard", []string{ingress + ".*.from_port", "port"}, []string{
			ingress + "[0].from_port -> " + ingress + "[0].port",
			ingress + "[1].from_port -> " + ingress + "[1].port",
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			args := append([]string{"rename"}, tt.args...)

			_, stderr, err := run(t, file, append(args, "--noop")...)
			require.NoError(t, err)
			assert.Equal(t, "would rename: "+strings.Join(tt.want, "\nwould rename: ")+tt.overwrites+"\n", stderr)
			assert.Equal(t, before, read(t, file))
			assert.Empty(t, backups(t, file))

			_, stderr, err = run(t, file, args...)
			require.NoError(t, err)
			assert.Equal(t, "renamed: "+strings.Join(tt.want, "\nrenamed: ")+"\nbackup: "+resolved(t, backups(t, file)[0])+"\n", stderr)
		})
	}
}

func TestRenameHidesSensitiveValues(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.tfstate")
	src := `{"version":4,"serial":1,"resources":[{"mode":"managed","type":"a","name":"b","instances":[{
		"attributes":{"auth":{"key":"secret1","token":"secret2"}},
		"sensitive_attributes":[[{"type":"get_attr","value":"auth"}]]}]}]}`
	require.NoError(t, os.WriteFile(file, []byte(src), 0o600))
	_, stderr, err := run(t, file, "rename", "--noop", "--overwrite", "a.b.auth.token", "key")
	require.NoError(t, err)
	assert.Equal(t, "would rename: a.b.auth.token -> a.b.auth.key (overwrites (sensitive))\n", stderr)
}

func TestRenameToSameKey(t *testing.T) {
	file := fixture(t)
	before := read(t, file)
	_, stderr, err := run(t, file, "rename", db+"tags.Name", "Name")
	require.NoError(t, err)
	assert.Equal(t, "no changes\n", stderr)
	assert.Equal(t, before, read(t, file))
}

// Map elements are the same only if all of their values are.
func TestAppendSimilarMaps(t *testing.T) {
	const ingress = "aws_security_group.sg.ingress"
	for _, elem := range []string{
		`{"from_port":80}`,
		`{"from_port":80,"to_port":80}`,
		`{"from_port":80,"ports":[]}`,
		`{"from_port":80,"ports":["443"]}`,
		`{"from_port":null,"ports":["80"]}`,
	} {
		t.Run(elem, func(t *testing.T) {
			file := fixture(t)
			_, _, err := run(t, file, "append", ingress, elem)
			require.NoError(t, err)

			out, _, err := run(t, file, "get", ingress+".2")
			require.NoError(t, err)
			assert.JSONEq(t, elem, out)

			_, _, err = run(t, file, "append", ingress, elem)
			require.ErrorContains(t, err, "same element")
		})
	}
}

// A failed command must not touch the file.
func TestErrors(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"get", "aws_foo.bar"}, "no match in the state"},
		{[]string{"get", "aws_foo.*.id"}, "no match in the state"},
		{[]string{"get", "aws_db_instance"}, "no match in the state"},
		{[]string{"get", db + "nope"}, "no such key"},
		{[]string{"get", db + "nope.x"}, "no value"},
		{[]string{"get", db + "engine_version.x"}, "not a map or a list"},
		{[]string{"get", db + "tags[0]"}, "not a list"},
		{[]string{"get", "aws_instance.web.ami"}, "must include a key"},
		{[]string{"get", "aws_instance.web[1].ami"}, "no instance"},
		{[]string{"get", `aws_instance.web["0"].ami`}, "no instance"},
		{[]string{"get", "aws_instance.web.0.sg_ids.3"}, "no element 3"},
		{[]string{"get", "aws_instance.web.0.sg_ids.x"}, "needs an index"},
		{[]string{"get", "module.svc.module.q.aws_sqs_queue.q.name"}, "module instance key"},
		{[]string{"set", "aws_foo.bar.id", "x"}, "no match in the state"},
		{[]string{"set", "aws_db_instance.main", "x"}, "must point to an attribute"},
		{[]string{"set", "aws_instance.web", "x"}, "must point to an attribute"},
		{[]string{"set", "aws_instance.web.ami", "x"}, "must include a key"},
		{[]string{"set", db + "engine_version", "16.4"}, "--overwrite"},
		{[]string{"set", db + "engine_version.x", "1"}, "not a map or a list"},
		{[]string{"set", db + "timeouts.0.x", "1"}, "no element 0"},
		{[]string{"set", db + "allocated_storage", "--overwrite", "abc"}, "not a number"},
		{[]string{"set", db + "multi_az", "--overwrite", "0"}, "not true or false"},
		{[]string{"set", db + "tags", "--overwrite", "x"}, "not a JSON object"},
		{[]string{"set", "aws_instance.web.0.sg_ids", "--overwrite", "sg-9"}, "not a JSON list"},
		{[]string{"set", db + "foo", "{"}, "not valid JSON"},
		{[]string{"set", db + "foo", `{"a":1,"a":2}`}, "duplicate key"},
		{[]string{"set", db + "foo", "[1] 2"}, "not valid JSON"},
		{[]string{"append", "aws_instance.web.0.sg_ids", "sg-1"}, "same element"},
		{[]string{"append", "aws_security_group.sg.ingress.0.ports", "-t", "number", "80"}, "same element"},
		{[]string{"append", "aws_security_group.sg.ingress", `{"ports":["80"],"from_port":80}`}, "same element"},
		{[]string{"append", db + "engine_version", "x"}, "not a list"},
		{[]string{"append", "aws_security_group.sg.ingress", "x"}, "not a JSON object"},
		{[]string{"delete", db + "apply_immediately"}, "no value"},
		{[]string{"delete", db + "tags.Nope"}, "no value"},
		{[]string{"delete", "aws_db_instance.main"}, "must point to an attribute"},
		{[]string{"delete", "--force", "aws_db_instance.main"}, "must point to an attribute"},
		{[]string{"delete", "--force", "aws_db_instance.nope.tags"}, "no match in the state"},
		{[]string{"delete", "--force", "aws_instance.web.1.ami"}, "no instance with the key"},
		{[]string{"delete", "--force", db + "engine_version.x"}, "not a map or a list"},
		{[]string{"rename", db + "tags.Name", "app.role"}, `tags["app.role"] already has a value (use --overwrite)`},
		{[]string{"rename", db + "tags.Name", ""}, "the new key is empty"},
		{[]string{"rename", db + "tags.Nope", "x"}, "no such key"},
		{[]string{"rename", db + "tags.Nope", "Nope"}, "no such key"},
		{[]string{"rename", db + "timeouts.create", "x"}, "no value"},
		{[]string{"rename", db + "tags.*", "x"}, "another key of the same map"},
		{[]string{"rename", db + "tags.*", "--overwrite", "Name"}, "another key of the same map"},
		{[]string{"rename", db + "engine_version", "x"}, "an attribute of a resource cannot be renamed"},
		{[]string{"rename", "aws_instance.web.0.sg_ids.0", "x"}, "a list element has no key"},
		{[]string{"rename", "aws_db_instance.main", "x"}, "must point to an attribute"},
		{[]string{"rename", "--force", db + "tags.Name", "app.role"}, "use --overwrite"},
		{[]string{"rename", "--force", db + "nope", "x"}, "an attribute of a resource cannot be renamed"},
		{[]string{"rename", "--force", "aws_db_instance.nope.tags.Name", "x"}, "no match in the state"},
		{[]string{"rename", "aws_db_instance.*.tags.Name", "x"}, "aws_db_instance.replica.tags"},
		// One of the two fails, so the other is not written either.
		{[]string{"set", "aws_instance.web.*.sg_ids", "[]"}, "aws_instance.web[0].sg_ids"},
		{[]string{"append", "aws_instance.web.*.sg_ids", "sg-1"}, "aws_instance.web[0].sg_ids"},
		{[]string{"delete", "aws_instance.web.*.sg_ids"}, "aws_instance.web[2].sg_ids"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			out, _, err := run(t, file, tt.args...)
			require.ErrorContains(t, err, tt.want)
			assert.Empty(t, out)
			assert.Equal(t, before, read(t, file))
			entries, err := os.ReadDir(filepath.Dir(file))
			require.NoError(t, err)
			assert.Len(t, entries, 1)
		})
	}
}

func TestInvalidPaths(t *testing.T) {
	st, err := tfsted.Load("testdata/basic.tfstate")
	require.NoError(t, err)
	for _, path := range []string{
		"", ".", "a.", "a..b", "a[", "a[0", "a[b]", "a[-1]", "a[01]", `a["b`, `a["b"`, `a["b"]c`, "a*.b", `a"b"`, "[0]",
	} {
		t.Run(path, func(t *testing.T) {
			_, err := st.Get(path)
			require.ErrorContains(t, err, "invalid path")
		})
	}
}

// Only the edited line and the serial may differ.
func TestMinimalDiff(t *testing.T) {
	file := fixture(t)
	want := strings.Replace(read(t, file), `"serial": 42`, `"serial": 43`, 1)
	want = strings.Replace(want, `"apply_immediately": null`, `"apply_immediately": false`, 1)

	_, stderr, err := run(t, file, "set", db+"apply_immediately", "false")
	require.NoError(t, err)
	assert.Equal(t, want, read(t, file))
	assert.Equal(t, "changed: "+db+"apply_immediately\nbackup: "+resolved(t, backups(t, file)[0])+"\n", stderr)
}

func resolved(t *testing.T, file string) string {
	t.Helper()
	file, err := filepath.EvalSymlinks(file)
	require.NoError(t, err)
	return file
}

func TestNoChange(t *testing.T) {
	file := fixture(t)
	before := read(t, file)
	_, stderr, err := run(t, file, "set", "--overwrite", db+"engine_version", "15.8")
	require.NoError(t, err)
	assert.Equal(t, "no changes\n", stderr)
	assert.Equal(t, before, read(t, file))
	assert.Empty(t, backups(t, file))
}

func TestNoop(t *testing.T) {
	tests := []struct {
		args []string
		want []string
	}{
		{[]string{"set", db + "apply_immediately", "false"}, []string{db + `apply_immediately: null -> false`}},
		{[]string{"set", db + "foo", "16.4"}, []string{db + `foo: (none) -> 16.4`}},
		{[]string{"set", db + "tags.Env", "<prod>"}, []string{db + `tags.Env: (none) -> "<prod>"`}},
		{[]string{"set", "--overwrite", db + "tags", `{"a": 1}`}, []string{db + `tags: {"Name":"db","app.role":"x"} -> {"a":1}`}},
		{[]string{"set", "--overwrite", "aws_db_instance.*.engine_version", "16.4"}, []string{
			`aws_db_instance.main.engine_version: "15.8" -> "16.4"`,
			`aws_db_instance.replica.engine_version: "14.1" -> "16.4"`,
		}},
		{[]string{"append", "aws_security_group.sg.ingress.0.ports", "443"}, []string{`aws_security_group.sg.ingress[0].ports: ["80"] -> ["80","443"]`}},
		{[]string{"append", "aws_instance.web.2.sg_ids", "sg-9"}, []string{`aws_instance.web[2].sg_ids: null -> ["sg-9"]`}},
		{[]string{"delete", db + "engine_version"}, []string{db + `engine_version: "15.8" -> null`}},
		{[]string{"delete", db + "tags.Name"}, []string{db + `tags.Name: "db" -> (deleted)`}},
		{[]string{"delete", "aws_instance.web.0.sg_ids.1"}, []string{`aws_instance.web[0].sg_ids[1]: "sg-2" -> (deleted)`}},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			file := fixture(t)
			before := read(t, file)
			out, stderr, err := run(t, file, append(tt.args, "--noop")...)
			require.NoError(t, err)
			assert.Empty(t, out)
			assert.Equal(t, "would change: "+strings.Join(tt.want, "\nwould change: ")+"\n", stderr)
			assert.Equal(t, before, read(t, file))
			assert.Empty(t, backups(t, file))
		})
	}
}

func TestNoopErrorAndNoChange(t *testing.T) {
	file := fixture(t)
	_, stderr, err := run(t, file, "set", "--noop", db+"engine_version", "16.4")
	require.ErrorContains(t, err, "--overwrite")
	assert.Empty(t, stderr)

	_, stderr, err = run(t, file, "set", "--noop", "--overwrite", db+"engine_version", "15.8")
	require.NoError(t, err)
	assert.Equal(t, "no changes\n", stderr)
}

func TestNoopHidesSensitiveValues(t *testing.T) {
	const src = `{"version":4,"serial":1,"resources":[{"mode":"managed","type":"a","name":"b","instances":[{
		"attributes":{"auth":{"token":"secret1"},"empty":null,"name":"n","password":"secret2"},
		"sensitive_attributes":[
			[{"type":"get_attr","value":"password"}],
			[{"type":"get_attr","value":"empty"}],
			[{"type":"get_attr","value":"auth"},{"type":"index","value":{"value":"token","type":"string"}}]
		]}]}]}`
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"set", "--overwrite", "a.b.password", "secret3"}, "a.b.password: (sensitive) -> (sensitive)"},
		{[]string{"set", "a.b.empty", "secret3"}, "a.b.empty: null -> (sensitive)"},
		{[]string{"set", "--overwrite", "a.b.auth.token", "secret3"}, "a.b.auth.token: (sensitive) -> (sensitive)"},
		{[]string{"set", "--overwrite", "a.b.name", "m"}, `a.b.name: "n" -> "m"`},
		{[]string{"delete", "a.b.password"}, "a.b.password: (sensitive) -> null"},
		{[]string{"set", "--overwrite", "a.*.auth.*", "secret3"}, "a.b.auth.token: (sensitive) -> (sensitive)"},
		{[]string{"set", "--overwrite", "-t", "string", "a.b.*", "x"}, "a.b.auth: (sensitive) -> (sensitive)\n" +
			"would change: a.b.empty: null -> (sensitive)\n" +
			`would change: a.b.name: "n" -> "x"` + "\n" +
			"would change: a.b.password: (sensitive) -> (sensitive)"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "f.tfstate")
			require.NoError(t, os.WriteFile(file, []byte(src), 0o600))
			_, stderr, err := run(t, file, append(tt.args, "--noop")...)
			require.NoError(t, err)
			assert.Equal(t, "would change: "+tt.want+"\n", stderr)
		})
	}
}

// When it is unclear what is sensitive, everything is.
func TestNoopHidesWholeResource(t *testing.T) {
	for name, paths := range map[string]string{
		"empty path":   `[[]]`,
		"unknown path": `["password"]`,
		"unknown step": `[["password"]]`,
		"unknown name": `[[{"type":"get_attr","value":{}}]]`,
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "f.tfstate")
			src := `{"version":4,"serial":1,"resources":[{"mode":"managed","type":"a","name":"b","instances":[{
				"attributes":{"password":"secret1"},"sensitive_attributes":` + paths + `}]}]}`
			require.NoError(t, os.WriteFile(file, []byte(src), 0o600))
			_, stderr, err := run(t, file, "set", "--noop", "--overwrite", "a.b.password", "secret2")
			require.NoError(t, err)
			assert.Equal(t, "would change: a.b.password: (sensitive) -> (sensitive)\n", stderr)
		})
	}
}

func TestRepeatedEditsKeepEveryBackup(t *testing.T) {
	file := fixture(t)
	original := read(t, file)
	for _, v := range []string{"1", "2", "3"} {
		_, _, err := run(t, file, "set", "--overwrite", db+"engine_version", v)
		require.NoError(t, err)
	}
	assert.Contains(t, read(t, file), `"serial": 45,`)

	names := backups(t, file)
	require.Len(t, names, 3)
	found := false
	for _, name := range names {
		found = found || read(t, name) == original
	}
	assert.True(t, found)
}

func TestPermissionAndSymlink(t *testing.T) {
	file := fixture(t)
	require.NoError(t, os.Chmod(file, 0o640))
	link := filepath.Join(t.TempDir(), "link.tfstate")
	require.NoError(t, os.Symlink(file, link))

	_, _, err := run(t, link, "set", db+"foo", "x")
	require.NoError(t, err)

	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
	for _, name := range append(backups(t, file), file) {
		info, err := os.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	}
	assert.Contains(t, read(t, file), `"foo": "x"`)
}

func TestLoadErrors(t *testing.T) {
	tests := []struct{ src, want string }{
		{"", "not a tfstate file"},
		{"PK\x03\x04", "not a tfstate file"},
		{"[]", "not a JSON object"},
		{`{"version":4,"resources":[{"mode":"mana`, "unexpected EOF"},
		{"{}", "no version"},
		{`{"version":3}`, "state version 3"},
		{`{"serial":1,"encrypted_data":"x"}`, "encrypted"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "f.tfstate")
			require.NoError(t, os.WriteFile(file, []byte(tt.src), 0o600))
			_, err := tfsted.Load(file)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestMissingFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "none")
	for _, args := range [][]string{
		{"get", db + "foo"},
		{"set", db + "foo", "x"},
		{"append", db + "foo", "x"},
		{"delete", db + "foo"},
		{"rename", db + "tags.foo", "bar"},
	} {
		t.Run(args[0], func(t *testing.T) {
			_, _, err := run(t, file, args...)
			require.ErrorIs(t, err, os.ErrNotExist)
			assert.NoFileExists(t, file)
		})
	}
}

func TestDirectoryInsteadOfFile(t *testing.T) {
	_, _, err := run(t, t.TempDir(), "get", db+"foo")
	require.Error(t, err)
}

func TestReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}

	file := fixture(t)
	before := read(t, file)
	dir := filepath.Dir(file)
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	_, _, err := run(t, file, "set", db+"foo", "x")
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Equal(t, before, read(t, file))
	assert.Empty(t, backups(t, file))
}

func TestUnknownType(t *testing.T) {
	st, err := tfsted.Load("testdata/basic.tfstate")
	require.NoError(t, err)
	_, err = st.Set(db+"foo", "x", tfsted.Type("list"), false)
	require.ErrorContains(t, err, `unknown type "list"`)
}

func TestInstanceWithoutAttributes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f.tfstate")
	src := `{"version":4,"serial":1,"resources":[{"mode":"managed","type":"a","name":"b","instances":[{"index_key":0}]}]}`
	require.NoError(t, os.WriteFile(file, []byte(src), 0o600))
	_, _, err := run(t, file, "get", "a.b")
	require.ErrorContains(t, err, "a.b[0]: no attributes")
}

func TestMalformedState(t *testing.T) {
	const ok = `"mode":"managed","type":"a","name":"b"`
	tests := []struct{ name, body, want string }{
		{"no resources", ``, "no resources"},
		{"resource", `,"serial":1,"resources":[1]`, "not an object"},
		{"type", `,"serial":1,"resources":[{}]`, "no type or name"},
		{"module", `,"serial":1,"resources":[{"module":"x.y"}]`, "invalid module address"},
		{"module path", `,"serial":1,"resources":[{"module":"x["}]`, "invalid path"},
		{"instances", `,"serial":1,"resources":[{` + ok + `}]`, "no instances"},
		{"instance", `,"serial":1,"resources":[{` + ok + `,"instances":[1]}]`, "not an object"},
		{"attributes", `,"serial":1,"resources":[{` + ok + `,"instances":[{}]}]`, "no attributes"},
		{"serial", `,"resources":[{` + ok + `,"instances":[{"attributes":{}}]}]`, "no valid serial"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "f.tfstate")
			require.NoError(t, os.WriteFile(file, []byte(`{"version":4`+tt.body+`}`), 0o600))
			_, _, err := run(t, file, "set", "a.b.c", "x")
			require.ErrorContains(t, err, tt.want)
		})
	}
}
