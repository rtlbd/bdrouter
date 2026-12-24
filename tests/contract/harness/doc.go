// Package harness runs the pinned Bifrost image for the contract tests (work
// package 1.7 of docs/DEVELOPMENT_ROADMAP.md) and records what they find.
//
// It starts stacks of PostgreSQL, Bifrost and the mock upstream on networks
// without egress, plays the part of Core towards Bifrost, and writes one result
// per test. tests/contract/README.md explains how to write a test with it.
//
// It knows Bifrost's headers, routes and tables on purpose. ADR-04 constrains
// Core, not the tests of the gateway.
package harness
