# grpvn 0.15.5

Poor connectivity should not become a sign-in problem. Desktop token refresh
now saves a retry key before contacting the coordinator. If the server rotates
the token but its response is lost, the app recovers that exact response after
reconnecting or restarting, retaining the same profile and channel rights.

Refresh responses are stored encrypted, require the original token and exact
retry key, stay bound to the client and coordinator, and honor revocation.
Signing out while a refresh is in flight still wins. Access-token lifetimes and
channel permissions are unchanged.

Timeouts, truncated responses, rate limits and server failures retain saved
credentials and cached conversations. Unavailable-workspace errors use readable
connection/retry wording; an explicit invalid or revoked credential still locks
the workspace until sign-in.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS remains
ad-hoc signed and not notarized; Windows remains unsigned. Download checksums
are in `desktop-checksums.txt`.
