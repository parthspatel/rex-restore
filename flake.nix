{
  description = "rex-restore: bring back scrollback and running programs after a Rex server restart";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "aarch64-darwin"
        "x86_64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];
      forAll = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAll (pkgs: rec {
        rex-restore = pkgs.callPackage ./nix/package.nix { };
        default = rex-restore;
      });

      # "unit" runs the Go tests (the package's check phase). "e2e-compiles"
      # only builds the crash tests: they need a Rex server, which is an app
      # outside the store, so they run through "nix run .#e2e" instead.
      checks = forAll (pkgs: {
        unit = self.packages.${pkgs.stdenv.hostPlatform.system}.rex-restore;
        e2e-compiles = pkgs.callPackage ./nix/e2e.nix {
          rex-restore = self.packages.${pkgs.stdenv.hostPlatform.system}.rex-restore;
        };
      });

      apps = forAll (pkgs: {
        e2e = {
          type = "app";
          program = "${self.checks.${pkgs.stdenv.hostPlatform.system}.e2e-compiles}/bin/rex-restore-e2e";
        };
      });

      homeManagerModules.default = import ./nix/home-manager.nix self;
    };
}
