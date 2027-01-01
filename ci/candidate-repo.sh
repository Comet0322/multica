# Shared by publish.sh and push-local.sh; source it. Nothing here runs candidate code.
# usage: candidate_repo <owner/repo> <bundle> <target> <sha>
# Leaves the shell in a scratch clone that holds the verified candidate commit.
candidate_repo() {
    local repository=$1 bundle target=$3 sha=$4 work
    bundle=$(realpath "$2")
    [[ $target =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $sha =~ ^[0-9a-f]{40}$ ]]
    work=$(mktemp -d)
    git clone -q --bare --filter=blob:none "https://github.com/$repository.git" "$work"
    cd "$work"
    git fetch -q --no-tags https://github.com/multica-ai/multica.git "refs/tags/$target:refs/tags/$target"
    git fetch -q "$bundle" candidate
    [[ $(git rev-parse FETCH_HEAD) == "$sha" ]]
    git merge-base --is-ancestor "$target" "$sha"
}
