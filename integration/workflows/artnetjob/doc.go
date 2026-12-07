// Package artnetjob holds unit-style tests for this repository's Art-Net CI job: the Makefile split
// between the Art-Net contract packages and the rest (ARTNET_CONTRACT_PKGS, test-ci and the list-*
// targets), scripts/run-artnet-contracts.sh, and the artnet-contracts job in
// .github/workflows/test.yml.
//
// These tests need no server and send no Art-Net. They live under integration/workflows/ so that
// `make test-workflows` (which `make test-ci` also runs) picks them up.
package artnetjob
