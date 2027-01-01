# Fix: verify claims per read

Claim verification recomputes definition hashes and file evidence on every
read; a cached result can hide a changed observation or definition until the
daemon restarts.
