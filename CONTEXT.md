# HomeBox

HomeBox keeps household inventory separate from machine-generated suggestions.

## Language

**Item**:
An inventory record representing a kind of household possession.
_Avoid_: Individual unit, AI candidate

**AI job**:
A retained request for deferred work on an Item or Media. Its recorded state and model details are claims, not proof that a worker ran or that a result is current.
_Avoid_: Review candidate, verified model result

**Model interpretation**:
The exact model and preprocessing context needed to interpret a representation. Representations from different interpretations are not directly comparable.
_Avoid_: Generic model name, interchangeable model version

**Model registry claim**:
A recorded description of a model interpretation and whether it is marked active. It is not proof that the artifact is installed or usable.
_Avoid_: Verified installation, active worker

**Image embedding**:
A numerical representation used to compare visual similarity under one model interpretation. Similarity is not proof that two possessions or images are identical.
_Avoid_: Identity match, probability of identity

**Perceptual image hash**:
A compact visual-similarity hint derived under a specific pixel interpretation. Matching hashes do not establish identical images or possessions.
_Avoid_: Content digest, duplicate proof

**AI review candidate**:
A suggested value retained for human review. Its recorded source is a claim, not proof of model provenance.
_Avoid_: Curated value, approved Item field

**Curated Item field**:
An authoritative Item property maintained by a user, such as its name, brand or model.
_Avoid_: Raw candidate, inferred property

**Review decision**:
An explicit choice to accept a candidate, correct its value or reject it.
_Avoid_: Automatic approval, model result

**Selected Category**:
An existing Category explicitly chosen by a reviewer as the target of a classification decision. Its path provides context; candidate text alone does not identify it.
_Avoid_: Inferred Category, candidate label as identity

**Selected Tag**:
An existing Tag explicitly chosen by a reviewer as the target of a classification decision. Adding it does not imply removing other Tags.
_Avoid_: Inferred Tag, candidate label as identity

**Effective review value**:
The value selected by an acceptance or correction; a pending or rejected candidate has none. It can differ from a curated Item field after a later manual edit.
_Avoid_: Current Item value, original candidate
