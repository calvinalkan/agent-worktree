# This flake builds the `wt` worktree CLI, runs the repository's hermetic Go
# and Nix verification checks (`go vet`, `backpressure/*.sh`, `golangci-lint`,
# `go test -race`, `nixfmt`, `statix`, `deadnix`), and provides a development
# shell pinned to the exact toolchain those checks execute.

{
  description = "wt - git worktree manager for agentic coding workflows";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-25.11";
  };

  outputs =
    { self, nixpkgs }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system};
      inherit (nixpkgs) lib;

      version = "0.1.0";
      commit = self.shortRev or self.dirtyShortRev or "nix";

      goFileset = lib.fileset.unions [
        ./go.mod
        ./go.sum
        ./cmd
      ];

      goSrc = lib.fileset.toSource {
        root = ./.;
        fileset = goFileset;
      };

      lintSrc = lib.fileset.toSource {
        root = ./.;
        fileset = lib.fileset.unions [
          goFileset
          ./.golangci.yml
          ./backpressure
        ];
      };

      nixFiles = lib.fileset.toSource {
        root = ./.;
        fileset = lib.fileset.fileFilter (file: file.hasExt "nix") ./.;
      };

      # Nixpkgs installs ast-grep only as `bin/ast-grep` to avoid colliding with
      # shadow's `sg`, while `backpressure/test-helper-order.sh` invokes `sg`.
      astGrep = pkgs.symlinkJoin {
        name = "ast-grep-with-sg";
        paths = [ pkgs.ast-grep ];
        postBuild = ''
          ln -s "$out/bin/ast-grep" "$out/bin/sg"
        '';
      };

      # Production binary definition shared by `packages` and overridden at the
      # leaf by `checks` so all Go checks reuse one vendor derivation and test
      # the exact production build configuration.
      wtPackage = pkgs.buildGoModule {
        pname = "wt";
        inherit version;
        src = goSrc;
        subPackages = [ "cmd/wt" ];
        vendorHash = "sha256-Z8V1a3uJdG/lj6AP4Xly01MQSq/yBnB2/TuERrrj0o0=";

        ldflags = [
          "-s"
          "-w"
          "-X main.version=${version}"
          "-X main.commit=${commit}"
        ];

        # Package builds skip the git-backed E2E race suite for fast installs;
        # `checks.x86_64-linux.test` enables `doCheck` with `-race` against this
        # exact derivation.
        doCheck = false;

        meta = {
          description = "Git worktree manager for agentic coding workflows";
          mainProgram = "wt";
          platforms = [ system ];
        };
      };
    in
    {
      packages.${system} = {
        wt = wtPackage;
        default = wtPackage;
      };

      checks.${system} = {
        build = wtPackage;

        test = wtPackage.overrideAttrs {
          pname = "wt-test";
          inherit (wtPackage) goModules;
          doCheck = true;
          checkFlags = [ "-race" ];
          nativeCheckInputs = [
            pkgs.bash
            pkgs.coreutils
            pkgs.git
            pkgs.jq
            pkgs.util-linux
          ];
          preCheck = ''
            export HOME="$(mktemp -d)"
          '';
        };

        vet = wtPackage.overrideAttrs {
          pname = "wt-vet";
          inherit (wtPackage) goModules;
          buildPhase = ''
            runHook preBuild
            go vet ./...
            runHook postBuild
          '';
          installPhase = ''
            touch "$out"
          '';
        };

        lint = wtPackage.overrideAttrs (old: {
          pname = "wt-lint";
          src = lintSrc;
          inherit (wtPackage) goModules;
          nativeBuildInputs = (old.nativeBuildInputs or [ ]) ++ [
            astGrep
            pkgs.bash
            pkgs.git
            pkgs.golangci-lint
            pkgs.jq
            pkgs.parallel
            pkgs.ripgrep
          ];
          buildPhase = ''
            runHook preBuild
            export HOME="$(mktemp -d)"
            export GOLANGCI_LINT_CACHE="$HOME/golangci-lint"

            bash ./backpressure/no-lint-suppress.sh cmd/wt/*.go
            bash ./backpressure/test-helper-order.sh cmd/wt/*_test.go
            golangci-lint run ./...

            runHook postBuild
          '';
          installPhase = ''
            touch "$out"
          '';
        });

        formatting =
          pkgs.runCommand "wt-formatting-check"
            {
              nativeBuildInputs = [
                pkgs.findutils
                pkgs.nixfmt-rfc-style
              ];
            }
            ''
              find ${nixFiles} -type f -name '*.nix' -exec nixfmt --check {} +
              touch "$out"
            '';

        statix =
          pkgs.runCommand "wt-statix-check"
            {
              nativeBuildInputs = [ pkgs.statix ];
            }
            ''
              statix check ${nixFiles}
              touch "$out"
            '';

        deadnix =
          pkgs.runCommand "wt-deadnix-check"
            {
              nativeBuildInputs = [ pkgs.deadnix ];
            }
            ''
              deadnix --fail ${nixFiles}
              touch "$out"
            '';
      };

      devShells.${system}.default = pkgs.mkShell {
        packages = [
          astGrep
          pkgs.deadnix
          pkgs.git
          pkgs.go
          pkgs.golangci-lint
          pkgs.gnumake
          pkgs.jq
          pkgs.nixfmt-rfc-style
          pkgs.parallel
          pkgs.ripgrep
          pkgs.statix
          pkgs.util-linux
        ];
      };

      formatter.${system} = pkgs.nixfmt-rfc-style;
    };
}
