# simplgent Makefile.
#
# Live agents/ and tools/ are the source of truth; example/ is a generated
# snapshot (see example-sync). Build/test/vet targets are added with the
# main Makefile commit.

.PHONY: help
help:
	@echo "targets: example-sync — refresh example/agents and example/tools from the live config"

# Copy the live agents/ and tools/ config into the example/ snapshot.
# Note: example/ currently contains fixes that the live config does not, so
# running this WILL overwrite differences — run it only when intentionally
# re-generating the snapshot.
.PHONY: example-sync
example-sync:
	rsync -a agents/ example/agents/
	rsync -a tools/ example/tools/
