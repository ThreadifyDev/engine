# Pinned runtime build input

`harnest-2.9.0-py3-none-any.whl` is the runtime wheel used by the Threadify
agent archive builder and test runner. It includes Python source and Apache-2.0
license metadata.

- Upstream: https://github.com/Usefused/harnest
- Release: `v2.9.0`
- Revision: `3c8320e813553329c65686d78af49f84d43581de`
- SHA-256: `958442d02e5804fd6bf13a5f3a8c2c96f1273d37dd74a65c06069abd3f27b4d5`
- Build command: `uv build --wheel /path/to/harnest-v2.9.0 --out-dir /tmp/wheels`

The wheel was built from the unmodified upstream release tag. The committed
wheel is the immutable build input; rebuilding an uncommitted upstream checkout
is not part of Engine CI. Update the wheel and pinned compiler revision together,
review their source changes, rebuild all platform runtime archives, and regenerate
the embedded manifest together. Third-party dependencies use the hash-pinned
agent runtime lock. Python is the pinned portable CPython 3.12.14 distribution
installed by uv.
