## Shipping it from App Studio

Shipping is promoting the project in its Publishing tab, like any App Studio
project: there is no other way to production. Commit; the workflow builds
`ghcr.io/<owner>/<repo>/addon:sha-<commit>`, and once that build succeeded a
workspace admin deploys the commit. The first promotion asks the hub, as
that admin, for the **production add-on** (`<project>-prod`, under the
project's name in the catalog), and App Studio runs the image, pinned by its
digest, as the Instance `<project>-prod` with the add-on server's
kubeconfig. The server installs its API (and applies its migrations) and
publishes the add-on to the organization's workspaces when it starts; a
later promotion rolls the same Instance to the new commit. Promoting an older
release than the one in production rolls back the code, not the API or the
data: the older server re-installs its older API and serves on over a
database whose newer migrations it does not know. Make every migration one
the previous release can run against.

The project's workspace keeps the development add-on bound; other workspaces
bind the production one. Members of a workspace see a new build of the
pages once an admin of that workspace approved it.
