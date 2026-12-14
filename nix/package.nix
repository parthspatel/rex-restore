{ lib, buildGoModule }:

buildGoModule {
  pname = "rexkeep";
  version = "0.2.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../cmd
      ../internal
      ../shell
    ];
  };

  # No dependencies outside the Go standard library.
  vendorHash = null;

  subPackages = [ "cmd/rexkeep" ];

  # subPackages would limit the tests to cmd/rexkeep as well.
  checkPhase = ''
    runHook preCheck
    go test ./...
    runHook postCheck
  '';

  postInstall = ''
    install -Dm644 shell/rexkeep.zsh shell/rexkeep.bash -t $out/share/rexkeep
  '';

  meta = {
    description = "Bring back scrollback and running programs after a Rex server restart";
    license = lib.licenses.mit;
    mainProgram = "rexkeep";
    platforms = lib.platforms.unix;
  };
}
