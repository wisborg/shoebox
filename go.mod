module github.com/wisborg/shoebox

// The server: what this module requires is what the shoebox binary links.
// Build and test tools are a module of their own, in tools/, so that their
// dependencies never appear here (docs/plan.md, "Dependencies").

go 1.26.0

toolchain go1.27.4
