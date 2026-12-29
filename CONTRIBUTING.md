# Contributing

Require git and Go. The go command downloads the Go version specified in the module.

```sh
go build ./cmd/wagyubot
go vet ./...
go test ./...
```

Some tests are sensitive to timing, and one test compiles the application on six platforms, so the tests can fail on a heavily loaded machine. If a test fails, try to re-run the test on its own to determine whether the failure is due to the modification. If the modification modifies a file that is only compiled for one platform, run go vet with GOOS set to darwin, linux and windows.

When testing modifications on a deployed bot, use WAGYUBOT_DIR and WAGYUBOT_PORT to install the bot in a separate directory and run it on a separate port, in order to leave the existing bot installation intact. If running the setup, upgrade or uninstall commands, ensure that HOME is set to an empty directory. Do not use a key that controls money for testing.

## How changes are reviewed

Submit modifications as a pull request against main. GitHub Actions verifies the formatting, runs go vet on macOS, Linux and Windows, and runs the tests on all three. A maintainer reviews all modifications before they are merged.

Modifications that introduce new behaviour should be accompanied by a test that fails in the absence of the modification. The AI agent and the news may only hold the bot back, so modifications that let them do more will not be accepted. Modifications that affect keys, signing, the hosts that the program communicates with or the installation process will be more closely reviewed, so include a rationale with such modifications. Any new dependency should be small, well-established and clearly worth it. Modifications should be divided into commits that each implement a single modification, with single-line commit messages.

## Add a news source

<!-- Written together with the news source plugins. -->

## Releases

Each release is compiled from a clean checkout of the corresponding version tag, such as v1.2.3, and the release command enforces this. Push the version tag together with the release. Published version tags must not be moved. This allows anyone to compile the program from source and compare binaries.

```sh
git tag v1.2.3
go run ./cmd/release -version 1.2.3 <output folder>
git push origin v1.2.3
```
