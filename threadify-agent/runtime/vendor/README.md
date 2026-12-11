# Pinned runtime build input

`harnest-2.5.0-py3-none-any.whl` is the runtime wheel used by the Threadify
agent archive builder and test runner. It includes Python source and Apache-2.0
license metadata.

- Upstream: https://github.com/Usefused/harnest
- Release: `v2.5.0`
- Revision: `be164b2b6bf2bd1070491ed878bd2aeae94daf81`
- SHA-256: `79b1846967e412e05df5aeccfe70da7a38aa705e68e6becce91ffb1e99e65f16`
- Build command: `uv build --wheel /path/to/harnest-v2.5.0 --out-dir /tmp/wheels`

The wheel was built from the unmodified upstream release tag. The committed
wheel is the immutable build input; rebuilding an uncommitted upstream checkout
is not part of Engine CI. Update the wheel and pinned compiler revision together,
review their source changes, rebuild all platform runtime archives, and regenerate
the embedded manifest together. Third-party dependencies use the hash-pinned
agent runtime lock. Python is the pinned portable CPython 3.12.14 distribution
installed by uv.
