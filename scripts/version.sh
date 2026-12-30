#!/bin/sh
set -eu

source_file=internal/version/version.go
version=$(sed -n 's/^var Version = "\([^"]*\)"$/\1/p' "$source_file")
if ! printf '%s\n' "$version" | grep -Eq '^(dev|(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))$'; then
    printf 'Expected one version (dev or MAJOR.MINOR.PATCH) in %s\n' "$source_file" >&2
    exit 1
fi

development_version() {
    if [ "$version" = dev ]; then
        printf 'dev+%s\n' "$1"
    else
        printf '%s-dev+%s\n' "$version" "$1"
    fi
}

case "${1:-}" in
    --source)
        printf '%s\n' "$version"
        ;;
    --commit)
        development_version "$2"
        ;;
    "")
        if [ "$(git rev-parse --show-prefix 2>/dev/null || printf '.')" != "" ]; then
            # Tarballs carry the version directly and have no repository identity.
            printf '%s\n' "$version"
        else
            commit=$(git rev-parse --short HEAD)
            changes=$(git status --porcelain --untracked-files=no)
            if [ -n "$changes" ]; then
                development_version "$commit.dirty"
            elif [ "$version" != dev ] && [ "$(git tag --points-at HEAD --list "v$version")" = "v$version" ]; then
                printf '%s\n' "$version"
            else
                development_version "$commit"
            fi
        fi
        ;;
    *)
        printf 'Usage: sh scripts/version.sh [--source | --commit SHA]\n' >&2
        exit 2
        ;;
esac
