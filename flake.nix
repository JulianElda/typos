{
  description = "typos lints and formats the files Claude Code just edited";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = f:
        nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      # shortRev exists only for a clean tree, dirtyShortRev only for a
      # modified one, and neither for a source that isn't a git repo.
      rev = self.shortRev or self.dirtyShortRev or "unknown";
    in
    {
      packages = forAllSystems (pkgs: {
        default = pkgs.buildGoModule {
          pname = "typos";
          version = rev;
          src = self;

          # Changes with go.mod/go.sum. When it is stale the build fails and
          # prints the hash to put here.
          vendorHash = "sha256-KDk5eLsrvaCYvZZmdPG9/1AZKlpA3ZtOvyj4+PTJmLY=";

          env.CGO_ENABLED = 0;
          ldflags = [ "-s" "-w" "-X main.version=${rev}" ];

          # The tests create real git repos. The sandbox has no /usr/bin/git,
          # so they also cover the PATH fallback in internal/changes.
          nativeCheckInputs = [ pkgs.git ];

          meta = {
            description = "Lint and format the files Claude Code just edited, without writing to git";
            homepage = "https://github.com/JulianElda/typos";
            license = pkgs.lib.licenses.mit;
            mainProgram = "typos";
          };
        };
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            golangci-lint
            just
            git # the tests create real repos
          ];
        };
      });
    };
}
