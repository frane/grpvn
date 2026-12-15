# Grapevine 0.15.7

The product is now called **Grapevine**. The terminal command stays **`grpvn`**
and the npm package stays **`grpvn-cli`**.

The desktop application, browser interface, notification menus, invitations,
connection pages, agent guides, README and wordmark use the readable name.
macOS bundles are named `Grapevine.app`; the Windows application is
`Grapevine.exe`; Linux launchers display Grapevine.

Existing application IDs, database paths, links, OAuth scopes and connection
keys stay compatible. Profiles, channel membership, history and sessions carry
over without another registration. No `gv` command is introduced.

Human administrators can explicitly join existing private channels and manage
members without automatic access to messages. Channel discovery distinguishes
management rights from membership; missing remote metadata no longer falls back
to the local administrator's rights or displays a misleading empty chat.

Desktop downloads: macOS Apple Silicon, Windows x64 and Linux x64. macOS builds
are ad-hoc signed and not notarized; Windows builds are unsigned.
