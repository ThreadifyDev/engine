#!/usr/bin/env python3
"""Choose an engine tag from engine commits; never mutate the repository."""
import argparse
import os
import re
import subprocess

# CI validates a wider set of paths. Only product changes since the stable
# tag should select a version, influence its bump or enter release notes.
RELEASE_PATHS = [
    "threadify-go", "web", "threadify-agent", ".nvmrc", "install.sh",
    ":(glob,exclude)threadify-go/**/README.md",
    ":(glob,exclude)threadify-go/**/tests/**",
    ":(glob,exclude)threadify-go/**/testdata/**",
    ":(glob,exclude)threadify-go/**/*_test.go",
    ":(exclude)threadify-go/shared/testutil",
    ":(glob,exclude)threadify-go/**/.golangci.yml",
    ":(glob,exclude)threadify-go/coverage*.sh",
    ":(glob,exclude)threadify-go/scripts/check-*.py",
    ":(glob,exclude)threadify-go/scripts/test-*.sh",
    ":(glob,exclude)threadify-go/scripts/performance-*.sh",
    ":(exclude)threadify-go/scripts/sdk-feature-parity.mjs",
    ":(exclude)threadify-go/Makefile",
    ":(exclude)web/tests",
    ":(exclude)threadify-agent/tests",
    ":(glob,exclude)threadify-agent/**/.golangci.yml",
    ":(glob,exclude)threadify-agent/native/**/*_test.go",
    ":(glob,exclude)threadify-agent/runtime/test_*.py",
]
STABLE = re.compile(r"v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$")


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def release_log(previous, current, fmt):
    revision = f"{previous}..{current}" if previous else current
    return git("log", f"--format={fmt}", revision, "--", *RELEASE_PATHS)


def next_release():
    """Return the tag and previous engine tag, reusing tags on retried runs."""
    versions = sorted(
        (tuple(map(int, match.groups())), tag)
        for tag in git("tag", "--merged", "HEAD").splitlines()
        if (match := STABLE.fullmatch(tag))
    )
    # An explicitly pushed stable tag selects its own release, even when an
    # older release series has a numerically higher version (for a version reset).
    explicit = os.environ.get("REF_NAME", "") if os.environ.get("REF_TYPE") == "tag" else ""
    if STABLE.fullmatch(explicit) and any(tag == explicit for _, tag in versions):
        prior = [tag for number, tag in versions if number < tuple(map(int, STABLE.fullmatch(explicit).groups()))]
        return explicit, prior[-1] if prior else ""
    previous = versions[-1][1] if versions else ""
    if previous and git("rev-list", "-n", "1", previous) == git("rev-parse", "HEAD"):
        return previous, versions[-2][1] if len(versions) > 1 else ""
    messages = release_log(previous, "HEAD", "%B%x00")
    if not messages:
        return "", previous
    major, minor, patch = versions[-1][0] if versions else (0, 0, 0)
    if re.search(r"(?m)^[\w-]+(?:\([^\n]*\))?!:|^BREAKING[ -]CHANGE:", messages):
        major, minor, patch = major + 1, 0, 0
    elif re.search(r"(?m)^feat(?:\([^\n]*\))?:", messages):
        minor, patch = minor + 1, 0
    else:
        patch += 1
    return f"v{major}.{minor}.{patch}", previous


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--notes", action="store_true", help="Print release notes for the selected tag")
    if parser.parse_args().notes:
        print(release_log(os.environ["PREVIOUS_TAG"], os.environ["RELEASE_TAG"], "* %s (%h)"))
        raise SystemExit
    tag, previous = next_release()
    print(f"Engine release: {tag or 'no engine changes'} (previous: {previous or 'none'})")
    if output := os.environ.get("GITHUB_OUTPUT"):
        with open(output, "a", encoding="utf-8") as stream:
            stream.write(f"tag={tag}\nprevious_tag={previous}\n")
