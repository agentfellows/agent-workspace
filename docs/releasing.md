# Making a release

Status: living document · Last updated: 2026-12-29
Related: [the release job](../.github/workflows/release.yml), [`CHANGELOG.md`](../CHANGELOG.md), [RFC 0036](rfcs/0036-several-applications.md)

One version number covers `aw`, the Go SDK and the packages of the TypeScript and Python SDKs. Pushing a version tag starts the release. GitHub builds and tests everything, then waits for the maintainer to approve.

```text
 git push v0.1.0 ──► build and test ──► the maintainer approves ──► PyPI ─┐
                                                                └─► npm ──┴─► a page on GitHub
```

**A published version cannot be replaced, and its number cannot be used again.** To correct a mistake, release the next number.

## Each release

1. **In a pull request,** set the new version in `sdk/typescript/package.json` (then `npm install` there) and in `sdk/python/pyproject.toml`. In `CHANGELOG.md`, give the version its date, as in `## 0.2.0, 2027-01-31`.
2. **Try the build:** `gh workflow run release.yml`. This publishes nothing.
3. **Tag the merged commit** on `main`:

   ```sh
   git tag v0.2.0 && git push origin v0.2.0
   ```

4. **Approve it.** GitHub sends an email. The packages that will be published are on the run's page, under Artifacts.
5. **Try the published packages** in an empty folder: `npm install @agentfellows/agent-workspace`, and `pip install agentfellows-workspace`.

If one site fails, run the failed jobs again. A package that is already published is skipped.

## Before the first release

This is done once. For 0.1.0 it was done on 2026-12-29, except npm's last step. No password or key is stored on GitHub: npm and PyPI each trust the release job itself.

**PyPI.** Sign in, open **Publishing** in your account, and add a pending publisher for GitHub:

| It asks for | Answer |
|---|---|
| The PyPI project | `agentfellows-workspace` |
| The owner and the repository | `agentfellows`, `agent-workspace` |
| The workflow | `release.yml` |
| The environment | `release` |

This does not reserve the name. It is ours from the first release on.

**npm.** Make the organisation `agentfellows`. npm trusts a job only for a package that exists, so the first version is published by hand:

1. Push the tag, and **do not approve yet**.
2. Download the packages from the run's page, and publish the one for npm:

   ```sh
   npm login
   npm publish ./agentfellows-agent-workspace-0.1.0.tgz --access public
   ```

   npm asks to confirm in the browser. It can take a minute or two until the package can be seen.

3. Approve the run. It sees that npm has the same package, and publishes the Python one.
4. On npm, open the package's settings, and add GitHub Actions as its trusted publisher with the same owner, repository, workflow and environment, and allow `npm publish`. npm forgets this if it is not used within 2 days, so do it just before the second release.
