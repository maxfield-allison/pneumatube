# Release artifacts

The CLI archives include `LICENSE`, `NOTICE` and `THIRD_PARTY_NOTICES`.
The container images install these files in `/usr/share/doc/pneumatube/`.
The experimental CPython guest has its own [gVisor runtime contract](cpython.md).

## Verify downloaded artifacts

Before using a release, check the [Pneumatube security advisories](https://github.com/maxfield-allison/pneumatube/security/advisories)
for a signing-key warning. If a warning affects your release or you cannot tell whether
it applies, stop even if the signature verifies. If you already installed the release,
follow the advisory's recovery guidance. If you stop because of a warning, use only a
version the advisory identifies as safe. Verify it using that release's tag and the steps
below.

Download `SHA256SUMS`, `SHA256SUMS.sigstore.json` and the files you want to use from
the same release page into one directory. In the source repository, select that release's
tag (for example, `v1.0.1`) and save the raw `docs/release.pub` as `release.pub` in the
same directory.

Open a terminal in that directory. With
[Cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3.1.7 installed, paste
this function into your shell. It verifies the checksum list's signature before checking
each filename you pass to it. It requires one checksum entry for each exact filename and
uses `shasum` on systems without `sha256sum`.

```sh
verify_release_files() (
  export LC_ALL=C
  test "$#" -gt 0 || exit 1
  cosign verify-blob --key release.pub --rekor-threshold=0 \
    --bundle SHA256SUMS.sigstore.json SHA256SUMS || exit 1
  for artifact in "$@"; do
    checksum=$(RELEASE_ARTIFACT="$artifact" awk '
      BEGIN {
        name = ENVIRON["RELEASE_ARTIFACT"]
        invalid = (name !~ /^[A-Za-z0-9._-]+$/ || name ~ /^-/ || name == "." || name == "..")
        if (invalid) exit 3
      }
      $2 == name { count++; line = $0 }
      END {
        if (invalid) exit 3
        if (count != 1 || substr(line, 67) != name) exit 1
        print line
      }
    ' SHA256SUMS) || {
      if [ "$?" -eq 3 ]; then
        printf 'Use a release basename with letters, digits, dots, underscores or hyphens.\n' >&2
      else
        printf 'Expected one checksum entry for %s\n' "$artifact" >&2
      fi
      exit 1
    }
    if command -v sha256sum >/dev/null 2>&1; then
      printf '%s\n' "$checksum" | sha256sum -c - || exit 1
    else
      printf '%s\n' "$checksum" | shasum -a 256 -c - || exit 1
    fi
  done
)
```

Cosign prints `Verified OK` and warns that it skipped the transparency log. Release
signatures use the project's own key and no public log. Each file that passes its checksum
check prints `OK` next to its name. Stop if the verification command fails.

The signed list covers the CLI and container archives and their accompanying release assets.
GitHub's generated **Source code** downloads and individual files from the tagged source,
such as `requirements-monty.txt`, are outside the signed list. The key and signature bundle
are inputs to the signature check.

To run the container images, see [Use the release images](containers.md#use-the-release-images).

## Use the command-line program

Download and verify the archive for your system. The filenames end in `linux-amd64.tar.gz`,
`linux-arm64.tar.gz`, `darwin-amd64.tar.gz` (Intel Mac) or `darwin-arm64.tar.gz` (Apple silicon).
Set `archive` to the name of the file you downloaded.

```sh
archive=pneumatube-1.0.1-linux-amd64.tar.gz
verify_release_files "$archive" &&
  mkdir pneumatube &&
  tar -xzf "$archive" -C pneumatube &&
  ./pneumatube/pneumatube version
```

The last command prints the installed Pneumatube version.

The macOS program has no Apple developer signature. If you downloaded the archive with a
browser and macOS blocks the program, verify the archive first, then remove the download mark:

```sh
xattr -d com.apple.quarantine pneumatube/pneumatube
```

The archive does not include a script engine. For TypeScript, download
[Deno 2.9.8](https://github.com/denoland/deno/releases/tag/v2.9.8) and put its `deno` program
beside `pneumatube`, or set `PNEUMATUBE_DENO` to its path.

For Python scripts, save the raw `requirements-monty.txt` from the same source tag as
your CLI archive. With CPython 3.11 or newer, install the reviewed engine and point
Pneumatube at it:

```sh
python3 -m venv monty
monty/bin/pip install --require-hashes --only-binary :all: -r requirements-monty.txt
export PNEUMATUBE_PYTHON="$PWD/monty/bin/python"
```

Use [MCP upstreams](upstreams.md) to set up your tools in `pneumatube.yaml`.
If you installed only the Python engine, add this line at the top level of the file.
Otherwise Pneumatube looks for TypeScript by default.

```yaml
default_language: python
```

Run `check` to see which engines are available and how many functions the model can use.
Run `inspect` to see the first page of function names and signatures.

```sh
./pneumatube/pneumatube check --config pneumatube.yaml
./pneumatube/pneumatube inspect --config pneumatube.yaml
```

## Build from source

The version comes from [internal/version/version.go](../internal/version/version.go).
`make build` uses that version for a source archive or a clean checkout at the
matching release tag. Untagged Git builds include the commit in a development
version. Use `make docker` to pass the same version into the image builds.

Run `python3 scripts/release.py archives` with Python 3.11 or newer and Go to
build the CLI archives, checksums and CycloneDX SBOMs. See the
[GitHub workflow](../.github/workflows/ci.yml) for the contributor checks.

## Updating dependencies and notices

Run `make notices` to regenerate the notices and `make check-notices` to
check them. The generator uses the Go package dependencies of the shipped
commands on the supported platforms with CGO off. It records upstream
license and notice files, and refuses unknown or changed license text
until `ci/licenses.json` is reviewed. To see the proposed fingerprints, run
`python3 scripts/notices.py --fingerprints`. Update the policy after reviewing
the new license texts. Versions appear in the generated
notices, so a dependency upgrade can require regeneration even when its
license text stays identical.

When changing Deno, Monty, Python wheel or runtime base pins, review the
exact incoming artifacts before updating the runtime section of the policy
and `ci/runtime-licenses.txt`. Record the upstream license texts and source
locations. The policy pins the reviewed runtime inputs and text as well as
the Deno and Python license identifiers. Debian base packages are separate
system components. Retain their license and copyright files and use the
image SBOM to identify the package versions for source distribution.

### Deno runner

The Linux runner includes the unmodified Deno binary and the committed
bundle in `/usr/share/licenses/deno/`. The release also provides
`deno-<version>-licenses.tar.gz` in `SHA256SUMS` for recipients who want the
notices without extracting an OCI image. The standalone CLI archives contain
only the Go CLI and its notices.

- `LICENSE` is Deno's MIT license. `THIRD_PARTY` covers the upstream Deno CLI
  Cargo graph for Linux amd64 and arm64 with the Linux release feature.
  It includes build dependencies and omits development-only dependencies.
- `NATIVE` carries supplemental licenses and source references for V8 and
  third-party code, ICU and ICU4X, TypeScript and its third-party notices,
  libdbus, vendored libraries, and Rust. `RUST-STD.html` is Rust's published
  standard-library copyright report.
- `SOURCE` links to the Deno source archive and exact source archives for
  the five MPL-covered crates. `PINS` identifies the Linux binaries by
  version and SHA-256.

`make check-deno-notices` compares the bundle to the Makefile and Dockerfile
pins offline. Image qualification checks the installed files against the
checkout. To update the bundle, install the upstream tag's Rust toolchain
and [cargo-about 0.9.2](https://crates.io/crates/cargo-about/0.9.2), update the
pins, and run `make deno-notices`. That command downloads the tagged source
and uses its locked dependency graph without building Deno. Review the
upstream Linux release feature for changes, confirm every source link, and
update `NATIVE`, `RUST-STD.html`, `SOURCE`, and the general runtime notice
policy for the new version. Commit the bundle so image and release builds
can copy it without downloading notices.

The inventory comes from the Cargo graph and Deno's vendored source. Deno
publishes no linker inventory for its binaries, so a prebuilt native
component could carry a patch the inventory does not show. The libdbus
notice keeps upstream's AFL-2.1 or GPL-2.0-or-later terms and its warning
about separately licensed files.

### Runtime bases and Monty

The pinned amd64 and arm64 Distroless bases provide files under `/usr/share/doc` and
`/usr/share/common-licenses`. Consult the image SBOM for exact versions
and [Debian Snapshot](https://snapshot.debian.org/) for matching sources.

| Runtime base | Contents from the base |
| --- | --- |
| `static-debian13` (dispatcher, fake upstream) | Debian base files, netbase, time-zone data including tzdata-legacy, media types, and CA certificates |
| `cc-debian13` (Deno runner) | Static base contents plus glibc, OpenSSL, zlib, zstd, and GCC runtimes including libgcc, libgomp, and libstdc++ |
| `python3-debian13` (Monty and CPython runners) | CC base contents plus Python 3.13 and its standard library and venv, bzip2, Berkeley DB, Expat, xz, SQLite, UUID, ncurses, e2fsprogs' com_err, libcrypt, Kerberos and keyutils, libnsl, readline, libtirpc, and libffi |

GCC runtimes share `gcc-14-base/copyright`. The Python base also shares
copyright files between ncurses and libtinfo, and between the Python
standard library and minimal library. Both Linux Python base images include
`venv` files. The Monty and CPython runners add
`/usr/share/doc/python3.13/copyright`, which resolves the inherited
`python3.13-venv` documentation link. The copied text from
`python3.13-minimal` matches the Debian `python3.13` copyright file for
source package version `3.13.5-2+deb13u5`. Go, Alpine and the Debian Python
wheel installer supply build inputs. The final images inherit only their
runtime bases.

### Monty runner

The Monty runner copies the `pydantic-monty` 1.7.0 Python package, the
`pydantic-monty-client` 1.7.0 CPython extension, the
`pydantic-monty-runtime` 1.7.0 worker executable and installed wheel
metadata, and `typing-extensions` 4.16.0. Both pinned Linux wheel sets carry
the runtime and typing-extensions license files in their `.dist-info`
directories. The wrapper and client wheels lack standalone license files.
The image includes `/usr/share/licenses/monty/` on Linux amd64 and arm64.
The release provides the same files in `monty-<version>-licenses.tar.gz`
and lists the archive in `SHA256SUMS`.

- `LICENSE` carries Monty's MIT text. `THIRD_PARTY` records the locked
  Cargo graphs for the worker and the extension with the wheel build features.
  It includes build dependencies and omits development-only dependencies.
- `NATIVE` covers bundled CPython modules, typeshed, AWS-LC, Zstandard and
  Rust. `RUST-STD.html.gz` contains Rust's standard-library copyright report.
- `SOURCE` identifies the wheel hashes, the release source and the exact
  source for the MPL-2.0 dependency. `PINS` binds the bundle to the wheel
  requirements and the Dockerfile's wheel install inputs.

Monty's release workflow builds wheels from the `v1.7.0` Git tag and
packages the source distributions separately. Both source distributions
share the tag's Cargo lockfile. The crate versions visible in the wheels
support that match. A Cargo graph lists the dependencies available to the
build. It cannot show which code the linker removed or independently
establish the provenance of the published binaries.

To refresh the bundle, update the Monty pins and identify the checkout and
features used by the upstream Linux builds. Compare the wheel hashes,
source distributions and lockfile. Install [cargo-about 0.9.2](https://crates.io/crates/cargo-about/0.9.2)
and a Rust toolchain that can resolve the checkout, then run
`python3 scripts/monty_notices.py --generate <toolchain>`. The command
refreshes `LICENSE`, `THIRD_PARTY` and `PINS` without compiling Monty.
Review and update `NATIVE`, `SOURCE`, the compressed Rust copyright report
for the compiler identified in the wheels, and the general runtime notice
policy. When the Python base changes, verify the venv and minimal package
source versions and the inherited copyright link. Run `make check-notices`
and commit the refreshed notices. Image qualification compares the installed
bundle to the checkout.
