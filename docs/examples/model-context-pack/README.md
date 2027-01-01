# Model-as-subject context pack (example)

Status: Stable — neutral, offline example pack. This directory shows how the
model layer maps onto existing context-pack primitives without adding
training, fine-tuning, embeddings, LLM calls, or a rules engine to Sandman.

| Model concept | Existing primitive |
| --- | --- |
| A specialised model | A subject record (`subjects/example-model.json`) with subject type `model`. |
| Its evaluation results | A graded, evidence-bound claim (`claims/evaluation.accuracy.json`) bound to the pack definition hashes and the observation file it was derived from. |
| Deployment constraints | Requirements (`requirements.json`): owner, evaluation dataset, accuracy claim, and a digested constraints artifact. |
| Ownership and evaluation links | Typed relation declarations (`relations.json`) with `cardinality` and reciprocal `inverse` predicates. |

The pack is data, not code. Domain content — real models, teams, datasets,
thresholds, and settling actions — belongs in a deployment's own pack, never
in this public example.

## Run it

```sh
sandman context validate --pack docs/examples/model-context-pack
sandman context list     --pack docs/examples/model-context-pack
sandman context coverage --pack docs/examples/model-context-pack \
  --subject docs/examples/model-context-pack/subjects/example-model.json \
  --as-of 2026-12-10
sandman context claims verify --pack docs/examples/model-context-pack
```

The example model satisfies all four requirements at the pinned reference
date, and its claim is `current` because every bound definition and evidence
file still matches.

## Relation constraints demonstrated

- `model.owned_by` has `cardinality: one` and `inverse: owns`; the reciprocal
  `team.owns` declaration names `owned_by` back.
- `model.evaluated_on` and `dataset.has_evaluation` are reciprocal `many`
  relations.
- Relation entries carry the target's `type`, and targets resolve to subject
  records in `subjects/`, so `context validate` checks cardinality, target
  type, and inverse reciprocity for every subject.

See [context-packs.md](../../guides/context-packs.md) for the full pack
contract, validation statuses, and `sandman context diff`.
