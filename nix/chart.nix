{ pkgs ? import (import ./sources.nix).nixpkgs { } }:
pkgs.mkShellNoCC {
  name = "zfs-chart-shell";
  buildInputs = with pkgs; [
    chart-testing
    kubernetes-helm
    helm-docs
    semver-tool
    yq-go
    crane
  ];

  shellHook = import ./common.nix;
}
