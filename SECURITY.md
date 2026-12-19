# Security

This is a personal portfolio project, not a supported product. If you find a
security problem anyway, please open a private report through GitHub's
"Report a vulnerability" button on this repository rather than a public issue.
I will reply as soon as I can.

Things that are in scope and that I would like to hear about:

- a way for a PreviewEnvironment to escape its namespace or gain more than
  the `preview-env-team` role,
- a way to make the operator write outside `preview-*` namespaces despite the
  admission policy in `config/policy`,
- anything in the CI or the example workflow that leaks credentials.
