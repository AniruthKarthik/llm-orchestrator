# Generate a Markdown knowledge base for any project

Use this prompt with an agent that can inspect the project and its available evidence. A later reader should be able to answer unfamiliar questions using only the resulting Markdown folder.

---

Build a self-contained Markdown knowledge base for the project at [project path or supplied artifacts]. Write to [output directory, default `docs/`] and identify the revision, release, artifact version, or date described. The materials could be code, research, policies, designs, datasets, operating instructions, or another kind of project. Adapt the documentation to the project and its readers.

The reader must be able to trace how a new question gets answered. Use the project’s actual operations, decisions, and artifacts to determine coverage. Treat any questions I provide as examples of the reasoning needed. Deliver Markdown only. Keep private data and credentials out of the documents, and leave the source and version history intact.

## Investigate the project

1. Identify the intended outcomes, actors, inputs, outputs and operating boundaries. Identify authoritative sources and where they disagree or depend on missing evidence.
2. Inventory all supported entry points, recurring or background operations, administrative actions and integration or extension points. Include state changes, approvals, decision rules, external dependencies and recovery. For a non-software project these may be procedures, reviews, experiments, or formal handoffs.
3. For each material operation, trace the trigger through the actual steps to its result. Capture who or what receives the input, checks it, reads or writes a record, makes decisions, issues external requests and exposes the outcome. Follow rejected, interrupted and repeated paths separately when their results differ.
4. Capture entities and identities, inputs and output shapes, valid states, transition preconditions, units, defaults, ordering, time limits, retry rules and consistency boundaries where they apply. Describe which artifacts are authoritative, which are copies or views, and how older versions are handled.
5. Cross-check claims against the strongest available evidence. Separate current behavior, historical results, planned work and unresolved claims. Supply synthetic examples and cite stable source references as provenance. Include enough explanation that the reader can follow the docs without opening the sources.

## Write the knowledge base

- Give the folder a starting point and an operation map. Index actions by actor, interface, component, artifact, decision or error. Link each row to its trace and related rules. Show whether an entry is covered, partial, excluded or unverified.
- Explain the system and its terminology in prose and diagrams as appropriate. Write ordered traces with entry points, key validations, decisions, writes and observations. Distinguish acceptance from completion where work is asynchronous.
- Document interfaces and operating modes with their auth, inputs, results, errors and limits. Include realistic, synthetic inputs and outputs for important operations, including failure and recovery.
- Show how to diagnose symptoms and locate changes. Identify the owning role or layer, related dependencies, invariant to preserve and tests or other evidence for verification. Preserve useful existing explanations while removing duplication.
- Keep essential links inside the output folder and explain the actual contracts next to pointers. Use links to evaluate claims or locate a future source change. Keep source listings, generated material and private records outside the handoff.

## Validate using the Markdown alone

Inventory the real entry points against the operation map. Resolve all local links and verify that every intended guide is indexed. Copy the folder to an isolated location or constrain the verification pass to its contents.

Derive fresh questions from the project evidence independently of any example questions I gave. Include normal use, decisions with competing conditions, failure paths, changes across boundaries and combinations of two or more operations where applicable. Give answers from the Markdown only and cite sections that establish each fact. Compare those answers to the source-derived expectations. When the answer needs source access to fill a known gap, improve the relevant trace or contract and check a new variation. Record which gaps still need evidence and which checks, such as production behavior, could not be reproduced.

Report the output location, snapshot, covered operations, verification performed and any relevant limits. Leave changes uncommitted unless I ask you to commit them.
