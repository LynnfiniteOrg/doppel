# Contributing to doppel

During beta, the most useful contributions are examples of a real app where
doppel missed a regression, reported a difference on unchanged code, or was
hard to set up. A small reproduction is valuable even if you have no fix yet.

If a bug might expose data or let someone access another run, follow the
[private reporting policy](.github/SECURITY.md) before sharing details.

## Before you start

Search the [issues](https://github.com/LynnfiniteOrg/doppel/issues) and
[open pull requests](https://github.com/LynnfiniteOrg/doppel/pulls) first.
If someone is already working on the problem, try their fix and share what
you observed.

- **Small bug fixes and documentation corrections** are welcome directly.
- **Larger fixes** should start with an issue describing the problem and a
  way to reproduce it.
- **Features, new integrations and changes to existing behaviour** need
  maintainer approval before implementation. Open an issue describing the
  workflow, where it falls short and the smallest change that would help.
  Wait for the maintainer to agree to the scope before writing the patch.

One person maintains doppel. Review capacity is limited, so unsolicited
feature PRs and broad rewrites may be closed without a detailed review.

## Show what happened

Include the doppel version or commit, OS, runtime, database and relevant
commands. Use a minimal project with synthetic data and test credentials.
Inspect excerpts for secrets, private URLs and local paths before sharing.
Keep raw stores, recordings and production data out of issues and PRs.

For a missed regression, describe the change you introduced, the scenario
that exercised it and the difference you expected. For a noisy comparison,
run the same scenario twice against unchanged code and identify what varied.
Check that both runs succeeded and reached the expected endpoints. See
[how to interpret a clean diff](docs/compatibility.md#when-a-clean-diff-can-mislead).

## Sending a pull request

1. Keep the PR focused on one problem. Include the tests and documentation
   needed for that change. Link the issue or feature approval when applicable.
2. For a bug fix, add a regression test where practical. Show how it fails
   before the fix and passes afterwards. For a performance change, include
   the workload, environment and before-and-after measurements. Use the
   [comparison benchmarks](benchmarks/README.md) for a reproducible workload.
3. Run the relevant tests. For example, use `go test ./internal/engine` for
   engine changes. For cross-platform changes, also run
   `python scripts/check-local.py`. State what you ran, what you observed and
   what remains untested.

Coding agents are welcome. The person opening the PR is responsible for
reviewing the changes, verifying the results and answering questions about
the patch. See the [agent guide](docs/agents.md) for working with doppel.

Maintainers can use the [roadmap issue workflow](docs/issue-workflow.md) to
reserve a task, check dependencies and hand off evidence for review.

## Contribution terms

Contributions intentionally submitted for inclusion in doppel are offered
under the [Apache License, Version 2.0](LICENSE). There is no separate contributor
licence agreement. Only submit material you have permission to contribute.
