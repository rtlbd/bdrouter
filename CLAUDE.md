Read the complete root CLAUDE.md and follow all project instructions.

We are starting BDRouter from a clean development stage.

The GitHub repository is public. No production server, domain configuration, hosting environment, or payment gateway has been configured yet.

Your first responsibility is to understand the existing repository, not assume an existing infrastructure.

TASK: PHASE 0 — REPOSITORY ANALYSIS AND ARCHITECTURE PLANNING.

1. Inspect all existing repository files.
2. Identify the current Git status.
3. Check existing project configuration.
4. Verify the current Bifrost OSS repository and documentation.
5. Identify supported providers and API capabilities.
6. Verify licensing and OSS/Enterprise boundaries.
7. Design the Go Core and Bifrost integration.
8. Design the PostgreSQL database architecture.
9. Design the customer API request lifecycle.
10. Design wallet reservation and billing settlement.
11. Identify security and financial risks.
12. Propose a clean monorepo structure.

Create these documentation files:

* docs/PRD.md
* docs/ARCHITECTURE.md
* docs/DATABASE_SCHEMA.md
* docs/API_SPECIFICATION.md
* docs/BILLING_DESIGN.md
* docs/SECURITY.md
* docs/DEVELOPMENT_ROADMAP.md

Before creating these files, inspect whether similar documentation already exists. Update existing files instead of creating duplicates.

Important:

* Do not assume a production domain.
* Do not assume a server exists.
* Do not assume payment gateway access exists.
* Do not add real secrets.
* Do not install unnecessary dependencies.
* Do not start a production deployment.
* Do not implement the entire application in one pass.
* Do not use unverified Bifrost functionality.
* Keep BDRouter Core independent of Bifrost internals.

At the end, provide:

1. Repository analysis.
2. Architecture decisions.
3. Documentation created or updated.
4. Risks and unresolved questions.
5. Recommended next development task.

Wait for review before moving into large-scale implementation.
