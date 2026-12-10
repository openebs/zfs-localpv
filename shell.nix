{ bootstrap ? false }:
let
  sources = import ./nix/sources.nix;
  pkgs = import sources.nixpkgs { };
  go = import ./nix/go.nix { inherit pkgs; };
  chart = import ./nix/chart.nix { inherit pkgs; };
  openshift-preflight = import "${sources.linux-utils}/nix/openshift-preflight.nix" { inherit pkgs; };
  fips-check = import "${sources.linux-utils}/nix/fips-check.nix" { inherit pkgs; };
in
pkgs.mkShell {
  name = "zfs-shell";
  inputsFrom = [ go ];
  buildInputs = chart.buildInputs ++ openshift-preflight.buildInputs ++ fips-check.buildInputs ++ (with pkgs; [
    git
    kubectl
    gnumake
    minikube
    which
    curl
    cacert
    util-linux
    jq
    zfs
    crane
    nixos-shell
    niv
  ]) ++ pkgs.lib.optional (builtins.getEnv "IN_NIX_SHELL" == "pure") pkgs.docker-client;

  shellHook = ''
    if [ "${toString bootstrap}" = "1" ]; then make bootstrap; fi
  '';
}
