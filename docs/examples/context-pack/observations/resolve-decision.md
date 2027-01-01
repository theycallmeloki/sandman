# Decision: local-first resolve

Embeddings and model calls in the daemon are non-goals. Pre-task resolve uses
keyword matching and relation traversal over static pack JSON so it stays
deterministic, offline, and inspectable.
