## Summary

Brief description of what this PR does and why.

## Changes

- Change 1
- Change 2

## Type

- [ ] Bug fix
- [ ] New feature
- [ ] Refactor
- [ ] Documentation
- [ ] Tests

## Checklist

- [ ] `go test -race ./...` passes
- [ ] `go vet ./...` passes
- [ ] New code has godoc comments on all exports
- [ ] No `// TODO` comments
- [ ] No secrets in logs or error messages
- [ ] No prompt/response content stored or logged (privacy)
- [ ] SQL uses parameterized queries (no string concatenation)
- [ ] RBAC checked in handler (defense-in-depth, not just route middleware)
- [ ] Commits are signed off (`git commit -s`, see [Licensing of Contributions](https://github.com/voidmind-io/voidllm/blob/main/CONTRIBUTING.md#licensing-of-contributions))
- [ ] Outside contributors: no changes to files under the VoidLLM Enterprise License
- [ ] Maintainers: a new file for a paid feature is matched by `scripts/commercial-files.txt` and has the header

## Testing

How was this tested? Which test cases were added?
