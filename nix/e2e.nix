# The end-to-end crash tests as a runnable program. They start a throwaway Rex
# server, so they cannot run in the build sandbox; this derivation compiles
# them, which keeps them from rotting, and "nix run .#e2e" runs them.
{
  lib,
  buildGoModule,
  makeWrapper,
  rex-restore,
}:

buildGoModule {
  pname = "rex-restore-e2e";
  inherit (rex-restore) version;

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../cmd
      ../internal
      ../shell
      ../e2e
    ];
  };

  vendorHash = null;
  nativeBuildInputs = [ makeWrapper ];

  buildPhase = ''
    runHook preBuild
    go vet -tags e2e ./e2e
    go test -tags e2e -c -o rex-restore-e2e.test ./e2e
    runHook postBuild
  '';

  doCheck = false;

  installPhase = ''
    runHook preInstall
    install -Dm755 rex-restore-e2e.test $out/libexec/rex-restore-e2e.test
    makeWrapper $out/libexec/rex-restore-e2e.test $out/bin/rex-restore-e2e \
      --set-default REXRESTORE_E2E_BIN ${rex-restore}/bin/rex-restore \
      --add-flags "-test.v -test.count=1"
    runHook postInstall
  '';

  meta.mainProgram = "rex-restore-e2e";
}
