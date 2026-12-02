# smokestack — instructions for Claude

Read `docs/DESIGN.md` for how the system works and `DEPLOY.md` for operations. Never add references to a specific operator, company or city (public, neutral project).

## Spec Kit workflow

Features are developed with [Spec Kit](https://github.com/github/spec-kit) (spec-driven development).
The constitution is `.specify/memory/constitution.md`; specs live in `specs/NNN-feature/`.

1. `/speckit-specify <what and why>` — the spec (no technical choices)
2. `/speckit-clarify` — optional, before planning when the spec has open questions
3. `/speckit-plan <technical direction>` — plan, research, data model, contracts
4. `/speckit-tasks` — ordered task list
5. `/speckit-analyze` — optional, consistency check across spec, plan and tasks
6. `/speckit-implement` — build, then `/speckit-converge` until it reports `Converged`

## Model mix (token budget)

Each Spec Kit skill pins its model in its `SKILL.md` front matter:

| Step | Model | Why |
|---|---|---|
| constitution, specify, clarify, plan, analyze | `opus` | decisions that are expensive to get wrong |
| tasks, checklist, implement, converge | `sonnet` | high-volume execution against a fixed plan |

Outside Spec Kit, use `haiku` sub-agents for mechanical work (searching the tree, renaming,
running and summarising test suites, translations of existing strings) and keep `opus` for
review of the final diff against the spec. After `specify integration upgrade`, re-apply the
`model:` lines (`specify` regenerates the skills).
