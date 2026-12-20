# Changelog

All notable changes are listed here. The format follows [Keep a Changelog](https://keepachangelog.com/), and the project will follow
[Semantic Versioning](https://semver.org/) from 1.0.

## [Unreleased]

First public version.

### Added
- The `berth` client: `up`, `shell`, `exec`, `ls`, `down`, `cp`, `rsync`, `run`, `jobs`, `logs`, `wait`, `kill`, `config`, `secret`, `limits`, `policy`, `aws`, `refresh`.
- Rootless Docker in an unprivileged pod (`hostUsers: false`).
- Policy per principal class and tier: timers with maxima, allowed tiers, quota.
- Credentials delegation (AWS session, named environment variables, named files) that never touches the home.
- Static binaries for Linux and macOS (amd64, arm64); end-to-end tests that run on Linux and macOS.
- A shell variant of the client in `contrib/bash`.
