# Expiring Quota First for a local CLIProxyAPI instance

This fork targets the macOS desktop build of CLIProxyAPI v8.1.23. A new session prefers the eligible account whose weekly window ends first. Session affinity, minimum remaining quota and provider capacity can override that preference. The scheduler learns windows from first-party OAuth responses. Without observations it cannot predict a reset.

Build locally from reviewed commits using Go 1.27.5 and Xcode command line tools. Run `./build.sh /absolute/private/path/expiring-quota-first.dylib`. To compile against your local server checkout, use a Go workspace containing both modules. Compare the printed digest with the one embedded into the server. Do not install from a plugin registry. This fork has no automatic publishing or release download step.

The default mode is shadow. Set `mode: active` in the plugin configuration to route. Keep the host and native library versions matched. Native libraries share the host's privileges and a crash can take down the service.

Encrypted state lives under ~/.config/cliproxyapi/scheduler or the private absolute directory set in CPA_SCHEDULER_DIR. A YAML state_file cannot redirect writes. State includes routing identities and quota observations. The key is in the same private directory, so someone with full user access can read both. Exclude the directory from shared backups. Stop the host before moving the directory or removing both files to reset learning. Legacy plaintext is never imported automatically.
