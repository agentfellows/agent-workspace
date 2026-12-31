# Making a release

Status: living document · Last updated: 2026-12-31
Related: [the release job](../.github/workflows/release.yml), [`CHANGELOG.md`](../CHANGELOG.md), [RFC 0036](rfcs/0036-several-applications.md)

One version number covers `aw`, the Go SDK, the packages of the TypeScript and Python SDKs, and the sandbox images ([RFC 0024](rfcs/0024-sandbox-images.md)). Pushing a version tag starts the release. GitHub builds and tests everything, then waits for the maintainer to approve.

```text
 git push v0.2.0 ──► build and test ──► the maintainer approves ──► PyPI ──────────┐
                                                                ├─► npm ───────────┤
                                                                └─► sandbox images ┴─► a page on GitHub
```

**A published version cannot be replaced, and its number cannot be used again.** To correct a mistake, release the next number.

## Each release

1. **In a pull request,** set the new version in `sdk/typescript/package.json` (then `npm install` there) and in `sdk/python/pyproject.toml`. In `CHANGELOG.md`, give the version its date, as in `## 0.2.0, 2027-01-31`.
2. **Try the build:** `gh workflow run release.yml`. This publishes nothing. It builds the images for both kinds of processor and starts each agent from them.
3. **Tag the merged commit** on `main`:

   ```sh
   git tag v0.2.0 && git push origin v0.2.0
   ```

4. **Approve it.** GitHub sends an email. The packages that will be published are on the run's page, under Artifacts.
5. **Try the published packages** in an empty folder: `npm install @agentfellows/agent-workspace`, and `pip install agentfellows-workspace`.
6. **Try the images** with the released `aw`: `go install github.com/agentfellows/agent-workspace/cmd/aw@v0.2.0`, then run a session.

If one site fails, run the failed jobs again. A package that is already published is skipped.

## The first time images are published

With 0.2.0, all six packages were public at once, and nothing had to be changed. GitHub may keep the package of a new image private until its owner says otherwise. After the first release with a new image, open its package under the organisation's **Packages**. If it is private, choose **Package settings → Change visibility → Public**. A public package cannot be made private again.

To check, sign out of the registry (`docker logout ghcr.io`), then `docker pull ghcr.io/agentfellows/agent-workspace/edge:0.2.0`.

## Before the first release

This is done once. For 0.1.0 it was done on 2026-12-29, and npm's last step on 2026-12-30. Since 0.2.0 the release job publishes to npm by itself. No password or key is stored on GitHub: npm and PyPI each trust the release job itself.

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
