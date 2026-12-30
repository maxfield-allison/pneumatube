# Contributing

Go 1.26 or newer is required. Run `make deno monty` once to install the pinned script engines; `make monty` needs Python 3.11 or newer. Run `make test build` before opening a pull request, and `make lint` if you have the linter (`make tools` installs it). If a change depends on upstream results, use the bundled fake server (`make fake`) or an invented fixture so other contributors can run the same test.

Describe the behavior that changes and the check that covers it. Keep live credentials, recordings and data out of issues and pull requests.

Contributions are accepted under the [Apache License 2.0](LICENSE), the license of the project.
