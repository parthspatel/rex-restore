{ lib, buildGoModule }:

buildGoModule {
  pname = "rex-restore";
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

  subPackages = [ "cmd/rex-restore" ];

  # subPackages would limit the tests to cmd/rex-restore as well.
  checkPhase = ''
    runHook preCheck
    go test ./...
    runHook postCheck
  '';

  postInstall = ''
    install -Dm644 shell/rex-restore.zsh shell/rex-restore.bash -t $out/share/rex-restore
  '';

  meta = {
    description = "Bring back scrollback and running programs after a Rex server restart";
    license = lib.licenses.mit;
    mainProgram = "rex-restore";
    platforms = lib.platforms.unix;
  };
}
