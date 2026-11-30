# AGENTS.md

## Coding rules

When a package has an errors.go file, declare all of the package's sentinel errors (package-level `var ErrX = errors.New(...)`) and error types in that file, never in any other file of the package.
