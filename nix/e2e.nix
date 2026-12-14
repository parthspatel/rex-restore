# The end-to-end crash tests as a runnable program. They start a throwaway Rex
# server, so they cannot run in the build sandbox; this derivation compiles
# them, which keeps them from rotting, and "nix run .#e2e" runs them.
{
  lib,
  buildGoModule,
  makeWrapper,
  rexkeep,
}:

buildGoModule {
  pname = "rexkeep-e2e";
  inherit (rexkeep) version;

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
    go test -tags e2e -c -o rexkeep-e2e.test ./e2e
    runHook postBuild
  '';

  doCheck = false;

  installPhase = ''
    runHook preInstall
    install -Dm755 rexkeep-e2e.test $out/libexec/rexkeep-e2e.test
    makeWrapper $out/libexec/rexkeep-e2e.test $out/bin/rexkeep-e2e \
      --set-default REXKEEP_E2E_BIN ${rexkeep}/bin/rexkeep \
      --add-flags "-test.v -test.count=1"
    runHook postInstall
  '';

  meta.mainProgram = "rexkeep-e2e";
}
