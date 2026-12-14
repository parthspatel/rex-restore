{
  description = "rexkeep: bring back scrollback and running programs after a Rex server restart";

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
        rexkeep = pkgs.callPackage ./nix/package.nix { };
        default = rexkeep;
      });

      # "unit" runs the Go tests (the package's check phase). "e2e-compiles"
      # only builds the crash tests: they need a Rex server, which is an app
      # outside the store, so they run through "nix run .#e2e" instead.
      checks = forAll (pkgs: {
        unit = self.packages.${pkgs.stdenv.hostPlatform.system}.rexkeep;
        e2e-compiles = pkgs.callPackage ./nix/e2e.nix {
          rexkeep = self.packages.${pkgs.stdenv.hostPlatform.system}.rexkeep;
        };
      });

      apps = forAll (pkgs: {
        e2e = {
          type = "app";
          program = "${self.checks.${pkgs.stdenv.hostPlatform.system}.e2e-compiles}/bin/rexkeep-e2e";
        };
      });

      homeManagerModules.default = import ./nix/home-manager.nix self;
    };
}
