{ bootstrap ? false }:
let
  sources = import ./nix/sources.nix;
  pkgs = import sources.nixpkgs { };
  openshift-preflight = import "${sources.linux-utils}/nix/openshift-preflight.nix" { inherit pkgs; };
  fips-check = import "${sources.linux-utils}/nix/fips-check.nix" { inherit pkgs; };
in
pkgs.mkShell {
  name = "zfs-shell";
  buildInputs = openshift-preflight.buildInputs ++ fips-check.buildInputs ++ (with pkgs; [
    chart-testing
    git
    go_1_26
    golint
    kubectl
    kubernetes-helm
    gnumake
    minikube
    semver-tool
    helm-docs
    yq-go
    which
    curl
    cacert
    util-linux
    jq
    zfs
    crane
    nixos-shell
  ]) ++ pkgs.lib.optional (builtins.getEnv "IN_NIX_SHELL" == "pure") [ pkgs.docker-client ];

  PRE_COMMIT_ALLOW_NO_CONFIG = 1;

  shellHook = ''
    unset GOROOT
    export GOPATH=$(pwd)/nix/.go
    export GOCACHE=$(pwd)/nix/.go/cache
    export TMPDIR=$(pwd)/nix/.tmp
    export PATH=$GOPATH/bin:$PATH
    mkdir -p "$TMPDIR"

    if [ "$IN_NIX_SHELL" = "pure" ]; then
      # working sudo within a pure nix-shell
      for sudo in /run/wrappers/bin/sudo /usr/bin/sudo /usr/local/bin/sudo /sbin/sudo /bin/sudo; do
        mkdir -p $(pwd)/nix/bins
        ln -sf $sudo $(pwd)/nix/bins/sudo
        export PATH=$(pwd)/nix/bins:$PATH
        break
      done
    else
      rm $(pwd)/nix/bins/sudo 2>/dev/null || :
      rmdir $(pwd)/nix/bins 2>/dev/null || :
    fi

    if [ "${toString bootstrap}" = "1" ]; then make bootstrap; fi
  '';
}
