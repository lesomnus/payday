# OpenSearch with nori, the Korean analyzer `search/searchopensearch` makes
# its indexes with: what splits 웹서버 into the words a search for 서버 finds,
# and 의자를 into 의자. The official image, with the plugin of its own release
# beside it; nothing else about the server changes. It is the image
# `scripts/with-opensearch.sh` runs, and so CI's, and the one a deployment is
# meant to run:
#
#   docker build -t payday-opensearch deploy/opensearch
#
# What it does not need it does not carry: every other plugin of the official
# image is taken out, since each takes heap and threads a node of a few
# gigabytes does not have to spare. The security plugin stays -- it is what
# makes a node ask who is calling, speak TLS, and narrow an account to its own
# indexes (docs/guide/search.md).
#
# The release is written once, here. Renovate moves it (`renovate.json`), and
# the digest below has to move with it by hand: the build fails until it does,
# which is the point of having one.
ARG OPENSEARCH_VERSION=3.10.1

FROM opensearchproject/opensearch:${OPENSEARCH_VERSION}
ARG OPENSEARCH_VERSION
# The plugin's release, and what it has to hash to: a download can be
# replaced, a digest cannot.
ARG NORI_SHA256=752033d9318f6983add6d781388c759c969cef3d07032cf79866cba13c10fabc
RUN curl -fsSL -o /tmp/analysis-nori.zip "https://artifacts.opensearch.org/releases/plugins/analysis-nori/${OPENSEARCH_VERSION}/analysis-nori-${OPENSEARCH_VERSION}.zip" \
	&& echo "${NORI_SHA256}  /tmp/analysis-nori.zip" | sha256sum -c - \
	&& /usr/share/opensearch/bin/opensearch-plugin install --batch file:///tmp/analysis-nori.zip \
	&& rm /tmp/analysis-nori.zip
# In passes, since a plugin another one needs is only taken out once that one
# is gone; and the list that is left is checked, so that a plugin a release
# adds which cannot be removed fails the build rather than ship.
RUN cd /usr/share/opensearch \
	&& for i in 1 2 3 4; do \
		for p in $(bin/opensearch-plugin list); do \
			case "$p" in \
				analysis-nori|opensearch-security) ;; \
				*) bin/opensearch-plugin remove "$p" > /dev/null 2>&1 || true ;; \
			esac; \
		done; \
	done \
	&& test "$(bin/opensearch-plugin list | sort | tr '\n' ' ')" = "analysis-nori opensearch-security "
