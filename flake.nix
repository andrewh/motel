{
  description = "motel: synthetic OpenTelemetry generator";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "0.13.0-unstable";
    in
    {
      packages = forAllSystems (pkgs: {
        default = self.packages.${pkgs.stdenv.hostPlatform.system}.motel;

        motel = pkgs.buildGoModule {
          pname = "motel";
          inherit version;

          # Only the files the Go build reads, so docs edits don't trigger a rebuild.
          src = pkgs.lib.fileset.toSource {
            root = ./.;
            fileset = pkgs.lib.fileset.unions [
              ./go.mod
              ./go.sum
              ./cmd
              ./pkg
              ./third_party
            ];
          };

          vendorHash = "sha256-W5Ua6EktA0v4B+SI0Ov+Y+2VNjuz17uTeXSvlHiIbHo=";

          subPackages = [ "cmd/motel" ];

          # buildTime is left at its default: a timestamp would make every build differ.
          ldflags = [
            "-s"
            "-w"
            "-X main.version=${version}"
            "-X main.commit=${self.shortRev or self.dirtyShortRev or "unknown"}"
          ];

          meta = {
            description = "Synthetic OpenTelemetry generator";
            homepage = "https://github.com/andrewh/motel";
            license = pkgs.lib.licenses.asl20;
            mainProgram = "motel";
          };
        };
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          inputsFrom = [ self.packages.${pkgs.stdenv.hostPlatform.system}.motel ];
          packages = [
            pkgs.gopls
            pkgs.gnumake
          ];
        };
      });
    };
}
