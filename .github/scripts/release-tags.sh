# The release tags of $GITHUB_REPOSITORY and their order, for
# release-guard.sh and tag-release.sh, which source this file (ADR 0012):
# tag.yml accepts only a version that release.yml's guard will then run.
# Needs gh with GH_TOKEN, awk and sort: GNU's or macOS's, since the
# release's macOS job runs the guard too.

# A release tag: vX.Y.Z, optionally with -alpha, -beta or -rc and .N.
release_tag_re='^v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)(\.[0-9]+)?)?$'

# release_tags prints the release tags of $GITHUB_REPOSITORY in release
# order, one per line; other tags that start with v, such as vtest, do not
# count. A failed request fails, rather than giving a shorter list.
release_tags() {
	local refs ref tag
	refs=$(gh api --paginate "repos/$GITHUB_REPOSITORY/git/matching-refs/tags/v" --jq '.[].ref') || return
	while IFS= read -r ref; do
		tag=${ref#refs/tags/}
		if [[ $ref == refs/tags/* && $tag =~ $release_tag_re ]]; then
			printf '%s\n' "$tag"
		fi
	done <<<"$refs" | release_order
}

# release_order sorts release tags from the lowest version to the highest,
# by the numbers of X.Y.Z, then alpha, beta, rc and the final, then .N,
# none first: v0.5.0-rc.1 comes before v0.5.0, rc before rc.0 and rc.1,
# and rc.9 before rc.10. Numbers, not sort -V, which macOS's sort reads
# differently.
release_order() {
	awk '{
		v = substr($0, 2); pre = ""; n = -1
		i = index(v, "-")
		if (i) { pre = substr(v, i + 1); v = substr(v, 1, i - 1) }
		split(v, x, ".")
		rank = 3
		if (pre != "") {
			j = index(pre, ".")
			if (j) { n = substr(pre, j + 1); pre = substr(pre, 1, j - 1) }
			rank = pre == "alpha" ? 0 : pre == "beta" ? 1 : 2
		}
		print x[1], x[2], x[3], rank, n, $0
	}' | LC_ALL=C sort -k1,1n -k2,2n -k3,3n -k4,4n -k5,5n | cut -d' ' -f6
}
