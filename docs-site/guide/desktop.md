# Desktop edition

The Desktop edition runs Kubron directly on your computer. It is the quickest way to explore Kubernetes with Kubron without deploying or maintaining a server. This guide takes you from a downloaded file to a running Kubron on **Windows**, **macOS** or **Linux**.

Check the [system requirements](/guide/installation#system-requirements) first, and [verify your download](/guide/installation#verify-your-download) before you run it.

[[toc]]

## Download

Get the latest release from [GitHub Releases](https://github.com/24DSO-lab/kubron/releases):

| Platform | Package |
|---|---|
| Windows (x64) | `Kubron_v<version>_windows-amd64.zip` |
| macOS (Apple Silicon + Intel) | `Kubron_v<version>_macos-universal.zip` |
| Linux (x64) | `Kubron_v<version>_linux-amd64.tar.gz` |
| Linux (Debian/Ubuntu) | `kubron_<version>_amd64.deb` |

Checksums are published in `SHA256SUMS.txt`, and release files include build provenance. See [Verify your download](/guide/installation#verify-your-download).

## Windows

### Requirements

- Windows 10 or 11, 64-bit.
- Microsoft Edge WebView2 Runtime. It ships with Windows 11 and with up-to-date Windows 10. If it is missing, the app will not be able to draw its window; install the *Evergreen Runtime* from [Microsoft](https://developer.microsoft.com/microsoft-edge/webview2/) and start Kubron again.

### Steps

1. Download `Kubron_v<version>_windows-amd64.zip` from the [Releases page](https://github.com/24DSO-lab/kubron/releases).
2. *(Recommended)* Verify the file: [checksum and provenance](/guide/installation#verify-your-download).
3. Right-click the zip, open **Properties**, and tick **Unblock** if the option is shown. Or run in PowerShell:

   ```powershell
   Unblock-File .\Kubron_v1.2.0_windows-amd64.zip
   ```

4. Extract the archive. It contains a single file, `Kubron.exe`. Put it in a folder you control, for example `C:\Tools\Kubron\` or `%LOCALAPPDATA%\Programs\Kubron\`.
5. Double-click `Kubron.exe`.

   If **Windows protected your PC** (SmartScreen) appears, choose **More info → Run anyway**. This is expected for builds that are not code-signed yet.

6. *(Optional)* Right-click `Kubron.exe` → **Show more options → Pin to Start** or **Send to → Desktop (create shortcut)**.

There is no installer and nothing is written to the registry. Kubron stores its data in `%USERPROFILE%\.kubron`.

## macOS

### Requirements

- A Mac with Apple Silicon or an Intel processor. The download is one universal build.

### Steps

1. Download `Kubron_v<version>_macos-universal.zip`.
2. *(Recommended)* Verify the file: [checksum and provenance](/guide/installation#verify-your-download).
3. Double-click the zip to extract `Kubron.app`, then drag it into **Applications**.
4. The first launch will be blocked because the app is not notarized yet. Do **one** of the following:

   - In Finder, **right-click** (or Control-click) `Kubron.app` → **Open** → **Open** in the dialog.
   - Or remove the quarantine flag in Terminal:

     ```bash
     xattr -dr com.apple.quarantine /Applications/Kubron.app
     ```

   - Or, if macOS says the app *"cannot be opened"*, go to **System Settings → Privacy & Security**, scroll to the message about Kubron and click **Open Anyway**.

5. After the first successful launch, macOS remembers your choice and Kubron opens normally.

Kubron stores its data in `~/.kubron`.

## Linux

Kubron needs **GTK 3** and **WebKitGTK 4.1**. Pick the install method for your distribution.

### Debian, Ubuntu and derivatives (`.deb`)

The package declares its dependencies (`libgtk-3-0`, `libwebkit2gtk-4.1-0`), so `apt` installs everything.

```bash
sudo apt install ./kubron_1.2.0_amd64.deb
```

Use the path to the file you downloaded. Installing with `apt install ./file.deb` (not `dpkg -i`) resolves dependencies for you.

The package installs:

| Path | Purpose |
|---|---|
| `/usr/bin/kubron` | The application |
| `/usr/share/applications/kubron.desktop` | Application-menu entry (category *Development*) |
| `/usr/share/icons/hicolor/512x512/apps/kubron.png` | Icon |
| `/usr/share/doc/kubron/` | `LICENSE` and `NOTICE` |

Start it from your application menu or by running `kubron` in a terminal.

To update, install the newer `.deb` the same way. Your data in `~/.kubron` is untouched. To remove:

```bash
sudo apt remove kubron
```

### Other distributions (`.tar.gz`)

1. Install the runtime libraries:

   ::: code-group

   ```bash [Fedora / RHEL]
   sudo dnf install gtk3 webkit2gtk4.1
   ```

   ```bash [Arch / Manjaro]
   sudo pacman -S gtk3 webkit2gtk-4.1
   ```

   ```bash [openSUSE]
   sudo zypper install libgtk-3-0 libwebkit2gtk-4_1-0
   ```

   ```bash [Debian / Ubuntu]
   sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0
   ```

   :::

   Package names differ slightly between distributions and versions. If a name is not found, search your package manager for `webkit2gtk` and pick the **4.1** variant.

2. Extract the archive. It contains one executable, `Kubron`:

   ```bash
   tar -xzf Kubron_v1.2.0_linux-amd64.tar.gz
   chmod +x Kubron
   ./Kubron
   ```

3. *(Optional)* Install it for your user so it is on your `PATH`:

   ```bash
   mkdir -p ~/.local/bin
   install -m 0755 Kubron ~/.local/bin/kubron
   ```

4. *(Optional)* Add a menu entry. Create `~/.local/share/applications/kubron.desktop`:

   ```ini
   [Desktop Entry]
   Type=Application
   Name=Kubron
   GenericName=Kubernetes Operations Workspace
   Comment=Workspace for Kubernetes operations across clusters
   Exec=%h/.local/bin/kubron
   Terminal=false
   Categories=Development;System;
   Keywords=kubernetes;k8s;cluster;kubectl;
   StartupWMClass=Kubron
   ```

   Some desktop environments do not expand `%h`. If the entry does not launch, write the absolute path instead, for example `/home/alex/.local/bin/kubron`.

To update, replace the executable with the new one. To uninstall, delete it and the `.desktop` file.

## First launch

On the first start Kubron has no users yet, so it asks you to create the local administrator account.

1. The **Welcome to Kubron** screen opens. Choose the interface language in the corner if you like. By default it follows your system language.
2. Enter a **username**: 3 to 32 characters, using Latin letters, digits, `.`, `-` and `_`.
3. Enter a **password** of at least 8 characters and confirm it.
4. Click **Create administrator**. You are signed in.

Afterwards Kubron shows a sign-in form when it starts. The account lives only on your computer; it is not an online account and nothing is sent anywhere.

::: tip Auto-logout
For safety, Kubron signs you out after a period of inactivity (15 minutes by default; an administrator can change it or turn it off). When it happens, open terminals, port-forwards and log streams are closed too.
:::

Next, [add your first cluster](/guide/first-cluster).

## Where Kubron keeps its data

Everything lives in one folder in your home directory:

| OS | Location |
|---|---|
| Linux, macOS | `~/.kubron` |
| Windows | `%USERPROFILE%\.kubron` |

| Item | Notes |
|---|---|
| `config.json` | Interface preferences such as theme and last active cluster |
| `users.json` | Local accounts |
| `clusters/` | Kubeconfigs of the clusters you added, plus their names, colours and tags |
| `updates.json` | Whether the daily update check is on, and the last result |
| `bugreport.json` | Optional mail server settings for [problem reports](/features/bug-reports); the password is encrypted |
| `bugreports/` | Reports that could not be sent yet and wait for a connection |

Kubron creates the folder so only your user can enter it (`0700`) and writes its configuration with owner-only permissions. Your original kubeconfig (for example `~/.kube/config`) is not modified.

**Backup:** copy the whole folder while Kubron is closed. **Reset:** close Kubron and delete the folder; the next start behaves like a fresh install.

## Update and uninstall

| | Windows | macOS | Linux `.deb` | Linux `.tar.gz` |
|---|---|---|---|---|
| **Update** | Replace `Kubron.exe` | Replace `Kubron.app` in Applications | `sudo apt install ./new.deb` | Replace the `Kubron` file |
| **Uninstall** | Delete `Kubron.exe` | Drag `Kubron.app` to the Trash | `sudo apt remove kubron` | Delete the file |

Kubron checks once a day whether a newer version exists and shows how to update; it never installs an update itself. See [Version and updates](/features/updates). Your clusters and account stay in `~/.kubron` through updates. Delete that folder only if you also want to remove your data. See the [changelog](https://github.com/24DSO-lab/kubron/blob/master/CHANGELOG.md) before upgrading across major versions.

## Troubleshooting

### Windows: "Windows protected your PC"
SmartScreen warns about apps without a code-signing certificate. Click **More info → Run anyway**. Verify the file first with the [checksum and provenance](/guide/installation#verify-your-download) steps if you want certainty.

### Windows: the window stays blank or the app closes immediately
Install or repair the **WebView2 Runtime** (see [Requirements](#requirements)). Also make sure the file was extracted from the zip; running `Kubron.exe` from inside the zip viewer can fail.

### macOS: "Kubron is damaged and can't be opened" or "cannot be opened because the developer cannot be verified"
This is Gatekeeper reacting to the quarantine flag. Use the right-click **Open** method or run `xattr -dr com.apple.quarantine /Applications/Kubron.app` as shown above.

### Linux: error about `libwebkit2gtk-4.1.so.0` or `libgtk-3.so.0`
A runtime library is missing. Install the packages from the steps above, then check what is still missing:

```bash
ldd ./Kubron | grep "not found"
```

If only `libwebkit2gtk-4.0` is available on your system (older distributions), your distribution is too old for the current builds. Use a newer release of the distribution or [build from source](/guide/build-from-source).

### Linux: the window opens but is blank or glitchy
Some GPU and Wayland combinations break WebKitGTK rendering. Try starting Kubron with the DMA-BUF renderer disabled:

```bash
WEBKIT_DISABLE_DMABUF_RENDERER=1 kubron
```

If that helps, add it to the `Exec=` line of your `.desktop` file as `env WEBKIT_DISABLE_DMABUF_RENDERER=1 kubron`.

### A cluster does not connect and the kubeconfig uses `exec`
Kubron signs in to Azure AKS (`kubelogin`), AWS EKS and Google GKE on its own. For any other `exec` credential plugin, Kubron shows the command, arguments and environment variable names and asks you to confirm before running it locally. The plugin must be installed and found on `PATH` by the app. Applications started from the macOS Dock or a Linux menu do not always inherit the `PATH` of your shell: start Kubron from a terminal to confirm, or give the kubeconfig the full path to the plugin command. Choosing **Always for this kubeconfig** is remembered in `exec-trust.json` in the [data folder](#where-kubron-keeps-its-data); delete that file to forget every decision. See [Connecting to Kubernetes](/features/cluster-auth).

### "Sign-in unavailable. The users file could not be read"
Kubron could not read `~/.kubron/users.json`, so it keeps the app closed rather than risk your data. Restore the file from a backup. See [Where Kubron keeps its data](#where-kubron-keeps-its-data).

### Still stuck?
Search or open an issue on [GitHub](https://github.com/24DSO-lab/kubron/issues/new/choose). Include your OS version, the Kubron version and what you tried.

## Connect a cluster

After the first launch, add a cluster from **Settings → Clusters** or the cluster switcher. Follow [Add your first cluster](/guide/first-cluster).

## Continue exploring

- [Product capabilities](/features/)
- [Keyboard shortcuts](/guide/shortcuts)
- [Choose another edition](/guide/getting-started)


## Desktop Autonomous Trigger processing (advanced)

Desktop Autonomous Trigger processing is opt-in. The receipt worker runs inside the Kubron Desktop process; Kubron Server and a background daemon are not required. The current Desktop mutating allowlist is limited to the reviewed `kubernetes.deployment.scale@1` action. Processor provisioning does not enable any other action.

### Configure the Processor in Desktop

Sign in to Kubron Desktop as a local administrator with **Cluster management** permission, then open **Technical identities** from the bottom of the sidebar. The Desktop Autonomous Processor panel is shown only in the native Desktop application. Its administrative Wails methods remain unavailable through Web RPC.

1. Click **Create Processor identity**. Kubron creates a real ServicePrincipal in Organization `local`, without a Team owner, and records the operation through the existing Identity service and Critical Audit.
2. Select that Processor identity. Choose a local Organization cluster, set a future expiry, and click **Create processing grant**. The grant contains only the reserved Trigger processing operation/action and the selected cluster. It does not grant Source actions or Kubernetes RBAC.
3. Click **Use selected Processor**. Kubron saves the selected identity in its application-managed Desktop configuration. No environment-variable editing, file editing, DevTools, curl or Web RPC is needed for the normal setup.
4. Fully quit and restart Kubron Desktop. The panel distinguishes the saved Processor from the identity actually loaded by the current process and displays whether a restart is required.
5. After restart, refresh the panel. It shows the Trigger worker state, the active Processor identity, processing grants (state, expiry and revision), and a diagnostic reason if the worker is stopped.

Use **Revoke grant** to revoke a processing grant, or **Revoke identity** to permanently revoke the Processor ServicePrincipal. Both operations require the current revision, use a unique mutation ID and pass through the audited application services. The UI asks for confirmation because revocation can stop receipt processing. A stale revision or insufficient administrator permission is rejected by the application.

The environment variable `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` remains an optional deployment override. If it is set, it takes precedence over the identity saved in the UI and can cause a configured/active mismatch. For ordinary administrator provisioning, leave it unset. If an override was previously configured, remove it from the launching environment before restarting to use the saved Desktop selection.

### Source execution identity is separate

The Source execution principal is not the Processor. In **Technical identities**, select the Source ServicePrincipal (not the Processor identity) and configure its cluster assignment and credential through **Credential setup**. Then create the required Source Action grant and short-lived local `operate` LocalPermissionGrant for the target cluster.

The current Desktop Source grant UI exposes only the reviewed Deployment Scale Action. The local `operate` permission belongs to the Source execution principal. Do not assign Processor processing authority to the Source, or Source Action/credential permissions to the Processor.

### Authorization boundaries and approval

The Processor processing Grant authorizes receipt processing only; the Source Action Grant authorizes the exact Kubron Action; the local `operate` grant is a Kubron-local permission. None of these proves Kubernetes RBAC. Before a Scale mutation, Kubron independently asks the Kubernetes Authorization API and performs typed ActionPreflight. Critical Audit and independent reviewer approval remain mandatory. The Processor cannot approve its own Plan. Any denial, unavailable or incomplete authorization response, unknown state, expired grant or revoked identity fails closed. There is no fallback to the interactive user.

### Verification and failure diagnosis

The Processor panel reports whether the worker is running, the configured and active identity IDs, and whether a restart is required. It distinguishes missing/invalid configuration, unavailable or revoked/suspended Processor identity, missing/expired processing grant, unavailable Desktop dependencies and worker composition errors. Inspect the Desktop process diagnostics for the underlying error; do not try to repair state by creating placeholder IDs or editing Kubron's files.

Changes to the saved Processor selection require a full Desktop restart. Grant revocation and expiry are checked again at the durable processing boundaries; revoking the active processing grant stops the local worker when no valid processing grant remains. The application never treats local `operate` as evidence of Kubernetes permissions.

### Process lifetime and session behavior

The Trigger worker belongs to the Desktop process. Minimizing the window or locking the operating-system session does not itself stop that process. Closing Kubron invokes shutdown: the Trigger worker is cancelled and Kubron waits for its in-flight receipt operation before closing the File-backed stores. If the process is forcibly terminated, a processing receipt remains durable; after its lease expires, a later launch can reclaim it and read back the same Plan/Run idempotency keys.

This crash/reopen guarantee is bounded: the automated crash test injects a worker failure after durable Plan and Run creation but before receipt completion, closes and reopens the File-backed graph, and verifies that the same handoff is recovered. It is not a literal OS process kill and does not simulate a crash after a Kubernetes request. An ambiguous external execution outcome is handled by the Run Engine's reconciliation/Unknown path; it must never be treated as permission to blindly repeat a side effect.

Kubron's idle sign-out changes the interactive user session. OS screen lock and Kubron sign-out are different events; do not assume that an interactive sign-out is equivalent to leaving the Desktop process and its authenticated execution context untouched. Validate the intended workstation/session policy during manual acceptance.
