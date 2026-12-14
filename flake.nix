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

      homeManagerModules.default = import ./nix/home-manager.nix self;
    };
}
