package lock

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// backend locks a state where a Terraform backend keeps it.
type backend interface {
	// path is the path of the state as Terraform records it in the lock.
	path() string

	// url is the location of the state to show to a person.
	url() string

	// lock takes the lock and leaves it in place. It returns a *lockedError
	// if the state is already locked.
	lock(ctx context.Context, i *info) error
}

// backends are the supported backends by the name that Terraform and
// --backend use. To support another one, implement backend, and add it here and to
// the enum of --backend.
var backends = map[string]func(context.Context, *workingDir) (backend, error){
	"s3": newS3Backend,
}

// openBackend opens the backend called name with the settings of wd.
func openBackend(ctx context.Context, name string, wd *workingDir) (backend, error) {
	open, ok := backends[name]
	if !ok {
		names := slices.Sorted(maps.Keys(backends))
		return nil, fmt.Errorf("the backend %q is not supported (supported: %s)", name, strings.Join(names, ", "))
	}

	// The settings are those of the backend in use and mean nothing to
	// another one.
	if wd.backend != name {
		return nil, fmt.Errorf("the working directory uses the backend %q, not %q", wd.backend, name)
	}

	return open(ctx, wd)
}
