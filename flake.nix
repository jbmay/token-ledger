{
  description = "Token Ledger — Centralized LLM usage & subscription ROI tracker + outbound-only agy collector";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs:
        let
          baseVersion = "0.1.0"; # x-release-please-version
          version = self.shortRev or "${baseVersion}-dirty";
          common = {
            inherit version;
            src = ./.;
            # Update vendorHash after modifying go.mod / go.sum (run `nix build` once to get the exact SRI hash).
            vendorHash = "sha256-KaVD94ODDlg57K972AWn+4iYR3+0H1pZbVOXrDoD0Pc=";
            env.CGO_ENABLED = 0;
            ldflags = [ "-s" "-w" "-X main.version=${version}" ];
          };
        in
        {
          token-ledger-server = pkgs.buildGoModule (common // {
            pname = "token-ledger-server";
            subPackages = [ "cmd/token-ledger-server" ];
            meta = with pkgs.lib; {
              description = "Centralized LLM token consumption & subscription ROI server";
              mainProgram = "token-ledger-server";
            };
          });

          token-ledger-collector = pkgs.buildGoModule (common // {
            pname = "token-ledger-collector";
            subPackages = [ "cmd/token-ledger-collector" ];
            meta = with pkgs.lib; {
              description = "Outbound-only agy and codex usage collector binary";
              mainProgram = "token-ledger-collector";
            };
          });

          token-ledger-collector-windows = pkgs.buildGoModule (common // {
            pname = "token-ledger-collector-windows";
            subPackages = [ "cmd/token-ledger-collector" ];
            doCheck = false;
            buildPhase = ''
              runHook preBuild
              CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
                go build -trimpath -ldflags="-s -w -X main.version=${version}" \
                -o token-ledger-collector.exe ./cmd/token-ledger-collector
              runHook postBuild
            '';
            installPhase = ''
              runHook preInstall
              install -Dm755 token-ledger-collector.exe "$out/bin/token-ledger-collector.exe"
              runHook postInstall
            '';
            meta = with pkgs.lib; {
              description = "Outbound-only agy usage collector binary for Windows (amd64)";
            };
          });

          token-ledger-collector-windows-arm64 = pkgs.buildGoModule (common // {
            pname = "token-ledger-collector-windows-arm64";
            subPackages = [ "cmd/token-ledger-collector" ];
            doCheck = false;
            buildPhase = ''
              runHook preBuild
              CGO_ENABLED=0 GOOS=windows GOARCH=arm64 \
                go build -trimpath -ldflags="-s -w -X main.version=${version}" \
                -o token-ledger-collector.exe ./cmd/token-ledger-collector
              runHook postBuild
            '';
            installPhase = ''
              runHook preInstall
              install -Dm755 token-ledger-collector.exe "$out/bin/token-ledger-collector.exe"
              runHook postInstall
            '';
            meta = with pkgs.lib; {
              description = "Outbound-only agy usage collector binary for Windows (arm64)";
            };
          });

          token-ledger-setup-windows = pkgs.buildGoModule (common // {
            pname = "token-ledger-setup-windows";
            subPackages = [ "cmd/token-ledger-collector" ];
            doCheck = false;
            buildPhase = ''
              runHook preBuild
              CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
                go build -trimpath -ldflags="-s -w -X main.version=${version}" \
                -o token-ledger-setup-windows-amd64.exe ./cmd/token-ledger-collector
              runHook postBuild
            '';
            installPhase = ''
              runHook preInstall
              install -Dm755 token-ledger-setup-windows-amd64.exe "$out/bin/token-ledger-setup-windows-amd64.exe"
              runHook postInstall
            '';
            meta = with pkgs.lib; {
              description = "Double-clickable Windows setup installer for Token Ledger collector and agy-usage-tracker plugin (amd64)";
            };
          });

          token-ledger-setup-windows-arm64 = pkgs.buildGoModule (common // {
            pname = "token-ledger-setup-windows-arm64";
            subPackages = [ "cmd/token-ledger-collector" ];
            doCheck = false;
            buildPhase = ''
              runHook preBuild
              CGO_ENABLED=0 GOOS=windows GOARCH=arm64 \
                go build -trimpath -ldflags="-s -w -X main.version=${version}" \
                -o token-ledger-setup-windows-arm64.exe ./cmd/token-ledger-collector
              runHook postBuild
            '';
            installPhase = ''
              runHook preInstall
              install -Dm755 token-ledger-setup-windows-arm64.exe "$out/bin/token-ledger-setup-windows-arm64.exe"
              runHook postInstall
            '';
            meta = with pkgs.lib; {
              description = "Double-clickable Windows setup installer for Token Ledger collector and agy-usage-tracker plugin (arm64)";
            };
          });

          default = self.packages.${pkgs.system}.token-ledger-collector;
        });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            kubernetes-helm
            sqlite
          ];
        };
      });
    };
}
