# Search Index Design

The local search index uses a deterministic lexical analyzer. Text is
normalized with Unicode NFKC, split into word tokens, lowercased, and filtered
against a small fixed stopword list. Each document is divided into
overlapping chunks so a query can match a passage without returning the whole
file.

## Ranking

For every term we store the posting list with token frequency. Term weight is
sublinear in frequency and scaled by an inverse document frequency factor.
Chunk weights are normalized to unit length, so a query score is the cosine
similarity between the query term weights and the chunk term weights. Results
are sorted by descending score with the chunk identifier as a stable
tie-breaker.

## Chunking

Chunk boundaries follow word tokens with a fixed token window and overlap.
Overlap keeps phrases near a boundary discoverable, while stable chunk
identifiers make index builds reproducible. Chunk manifests pin the content
hash of every chunk file.

## Serving

The search service loads the manifest, document records, and postings into
memory and verifies content hashes before serving queries. A valid index is
swapped atomically on reload; an invalid index is rejected while the last
known good index continues to answer requests and health reports degrade.

## Limits

This is a lexical index, not a semantic embedding model. Synonyms and
paraphrases are only matched when they share indexed terms.
