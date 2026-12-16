# tfsted

[![CI](https://github.com/winebarrel/tfsted/actions/workflows/ci.yml/badge.svg)](https://github.com/winebarrel/tfsted/actions/workflows/ci.yml)
[![codecov](https://codecov.io/gh/winebarrel/tfsted/branch/main/graph/badge.svg)](https://codecov.io/gh/winebarrel/tfsted)
[![AI Generated](https://img.shields.io/badge/AI%20Generated-Claude-orange?logo=anthropic)](https://claude.com/product/claude-code)

`tfsted` edits resource attributes in a local tfstate file. It can also lock a remote state while you edit a copy of it.

Its main use is to fill in the attributes that `terraform import` leaves null, which would otherwise show up as a change, or even a replacement, in the next plan.

It only changes the state, not the real resource. If you write a value that differs from the real one, the plan no longer shows the difference.

## Installation

Download a binary from the [releases page](https://github.com/winebarrel/tfsted/releases/latest), or:

```
go install github.com/winebarrel/tfsted/cmd/tfsted@latest
```

## Usage

```
tfsted get    <file> <path>
tfsted set    <file> <path> <value> [--overwrite] [--type TYPE] [--noop]
tfsted append <file> <path> <value> [--type TYPE] [--noop]
tfsted delete <file> <path> [--force] [--noop]
tfsted rename <file> <path> <new-key> [--overwrite] [--force] [--noop]
tfsted lock   [--backend s3]
```

| Command | No value (null or no key) | Has a value |
| --- | --- | --- |
| `get` | prints `null`; error without the key | prints it as JSON |
| `set` | writes the value | error; overwrites with `--overwrite` |
| `append` | creates a list with the element | adds the element; error if it is already there or the value is not a list |
| `delete` | error; skips it with `--force` | deletes it |
| `rename` | renames the key; error without the key, skips it with `--force` | renames the key |

- `set` and `append` also create the maps on the way to the value.
- `delete` sets an attribute of a resource to null. Below that, it removes the map key or list element. With `--force`, a missing value is not an error, and a map key or list element that is null is removed too.
- `rename` changes a map key, such as a tag. If the new key already has a value, it is an error; `--overwrite` overwrites it. With `--force`, a missing key is not an error. Attributes of a resource and list elements cannot be renamed.
- A resource that is not in the state is always an error.

The new key of `rename` is not a path, so a key with a dot needs no brackets: `tfsted rename f.tfstate aws_instance.web.0.tags.Role app.role`.

Put `--` before a value that starts with `-`: `tfsted set f.tfstate aws_foo.bar.baz -- -1`.

## Example

```
$ terraform import random_password.web abcdefgh
$ terraform plan
  # random_password.web must be replaced
      + keepers     = { # forces replacement

$ tfsted set terraform.tfstate random_password.web.keepers.ver 1
changed: random_password.web.keepers.ver
backup: terraform.tfstate.1797422728.backup

$ terraform plan
No changes. Your infrastructure matches the configuration.
```

For a remote state, edit a pulled copy. [Lock the state](#locking-a-remote-state) to keep others from changing it meanwhile:

```sh
id=$(tfsted lock)
terraform state pull > f.tfstate
tfsted set f.tfstate aws_db_instance.main.apply_immediately false
terraform state push -lock=false f.tfstate
terraform force-unlock "$id"
```

`-lock=false` is needed because `terraform state push` would otherwise stop at your own lock.

## Paths

A path is a resource address followed by the way to a value. Brackets can be written as dots:

| Path | Same as |
| --- | --- |
| `aws_instance.web[0].ami` | `aws_instance.web.0.ami` |
| `aws_instance.app["a"].ami` | `aws_instance.app.a.ami` |
| `module.svc["api"].aws_sqs_queue.q.name` | `module.svc.api.aws_sqs_queue.q.name` |
| `aws_security_group.sg.ingress[0].from_port` | `aws_security_group.sg.ingress.0.from_port` |
| `data.aws_ami.main.id` | |

Keys that contain a dot need brackets: `aws_instance.web.0.tags["app.kubernetes.io/name"]`.

A resource with `count` or `for_each` needs an instance key. Only `get` accepts one without it, if the path ends there, and prints a map of all instances:

```
$ tfsted get f.tfstate aws_instance.web
{
  "0": {
    "ami": "ami-111"
  },
  "1": {
    "ami": "ami-222"
  }
}
```

### Wildcards

`*` or `[*]` matches any one name, key or index. `get` prints a map keyed by what each `*` matched:

```
$ tfsted get f.tfstate 'aws_db_instance.*.engine_version'
{
  "main": "16.4",
  "replica": "15.8"
}
```

The other commands edit every match:

```sh
tfsted set f.tfstate 'aws_db_instance.*.apply_immediately' false
tfsted append f.tfstate 'aws_instance.web.*.vpc_security_group_ids' sg-333
```

If any match fails, nothing is written. No match at all is an error too.

## Dry run

`--noop` shows what `set`, `append`, `delete` and `rename` would change, without writing the file or a backup:

```
$ tfsted set --noop --overwrite f.tfstate 'aws_db_instance.*.engine_version' 16.4
would change: aws_db_instance.main.engine_version: "15.8" -> "16.4"
would change: aws_db_instance.replica.engine_version: "14.1" -> "16.4"
```

`rename` shows the old and the new path, and the value that `--overwrite` would overwrite:

```
$ tfsted rename --noop f.tfstate aws_db_instance.main.tags.Name name
would rename: aws_db_instance.main.tags.Name -> aws_db_instance.main.tags.name

$ tfsted rename --noop --overwrite f.tfstate aws_db_instance.main.tags.Name Role
would rename: aws_db_instance.main.tags.Name -> aws_db_instance.main.tags.Role (overwrites "primary")
```

It fails in the same cases as the real edit.

The values are shown, unlike without `--noop`. Attributes listed in `sensitive_attributes` of the state are printed as `(sensitive)`, but the state may not list every secret, so take care in CI logs.

## Types

The type of a value is decided by, in order:

1. `--type` (`-t`): `string`, `number`, `bool` or `json`
2. the type of the existing value (for `append`, of the existing elements)
3. the look of the value: `true` / `false`, a number, `null`, JSON if it starts with `[`, `{` or `"`, and otherwise a string

`null` always means null unless `--type string` is given.

The state does not contain the schema, so the third step can write `16.4` as a number where the schema has a string. Terraform converts between strings, numbers and booleans when it reads the state, so this is usually harmless.

For the same reason, a mistyped attribute name is not detected. Check the changed paths that are printed.

## Locking a remote state

`tfsted lock` takes the same lock as Terraform does, and leaves it in place. Run it in a directory where `terraform init` has been run:

```
$ tfsted lock
locked: s3://my-bucket/prod/terraform.tfstate
unlock with: terraform force-unlock 0cdf0202-1e32-111d-0d13-5d1e2153457d
0cdf0202-1e32-111d-0d13-5d1e2153457d
```

Only the ID goes to stdout. If the state is already locked, the holder is shown and the command fails.

- `--backend` selects the type of the backend, which has to be the one in use. Only `s3`, the default, is supported.
- The bucket, credentials and other settings come from `.terraform`, and the workspace is the selected one. A setting that `tfsted` does not know is an error.
- The lock is a lock file, an item in a DynamoDB table or both, depending on `use_lockfile` and `dynamodb_table`.

## Files

- The file is replaced atomically, and everything that was not edited is kept as it was.
- The `serial` is incremented, so that `terraform state push` accepts the file.
- Every edit leaves a backup named `<file>.<unix time>.backup`, like `terraform state mv` does. Backups contain the same secrets as the state.
- Only state version 4 (Terraform 0.12 and later) is supported. Encrypted OpenTofu states are not.
