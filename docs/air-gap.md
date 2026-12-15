# Install from a private registry

Every release from the next one on is also an imgpkg bundle,
`ghcr.io/b-team-hq/vks-terminal-vcenter/release:<version>`. It holds the GitHub release's files
(`supervisor-service.yaml`, the installer for each system and `SHA256SUMS`). Its ImagesLock lists,
by digest, the two images the service pulls: the server's, and the users' toolbox image. Both
images are pinned by digest in `supervisor-service.yaml`, so the copies on your registry are the
images the release tested.

## What you need

- [imgpkg](https://carvel.dev/imgpkg/) 0.49 or later, on a machine that can reach ghcr.io and on one
  that can reach your registry (one machine, if it reaches both).
- A registry the Supervisor can pull from, which it trusts as it does for any image, and where you
  can push to the repositories below (`docker login REGISTRY` first; imgpkg reads its login).
- Below, `REGISTRY` is that registry and its path prefix, such as `registry.example.com` or
  `registry.example.com/mirror`, and `VERSION` is the release.

## 1. Copy the release to a tarball

On a machine that reaches ghcr.io:

```bash
imgpkg copy -b ghcr.io/b-team-hq/vks-terminal-vcenter/release:VERSION --to-tar vks-terminal-vcenter-VERSION.tar
sha256sum vks-terminal-vcenter-VERSION.tar > vks-terminal-vcenter-VERSION.tar.sha256
```

imgpkg writes the tarball on your machine, so no release publishes a checksum for it: the file above
is yours, to check the copy once you have moved both files (`shasum -a 256` on macOS, for both
commands). What the tarball holds is checked by digest as imgpkg copies it. The release's
`SHA256SUMS` is for the files of the GitHub release, which step 2 pulls.

## 2. Copy it to your registry

On a machine that reaches your registry:

```bash
sha256sum -c vks-terminal-vcenter-VERSION.tar.sha256
imgpkg copy --tar vks-terminal-vcenter-VERSION.tar --to-repo REGISTRY/vks-terminal-vcenter/vks-terminal-vcenter
imgpkg pull -b REGISTRY/vks-terminal-vcenter/vks-terminal-vcenter:VERSION -o vks-terminal-vcenter-VERSION
```

imgpkg puts the bundle and both images into that one repository, by digest. The installer looks for
each image at the path it has on ghcr.io (see step 3), so copy the toolbox image to its own path too:

```bash
toolbox=$(grep -A1 'vks-terminal/role: toolbox' vks-terminal-vcenter-VERSION/.imgpkg/images.yml | grep -o 'sha256:[0-9a-f]*')
imgpkg copy -i REGISTRY/vks-terminal-vcenter/vks-terminal-vcenter@$toolbox --to-repo REGISTRY/vks-terminal/vks-terminal
```

## 3. Install

From the pulled folder, with the installer for this machine. On macOS or Linux (imgpkg does not
keep the installer's execute bit, so set it):

```bash
cd vks-terminal-vcenter-VERSION
installer=./install-vks-terminal_$(uname -s)_$(uname -m)
chmod +x "$installer"
"$installer" --files . --registry REGISTRY
```

On Windows, in PowerShell, from the same folder:

```powershell
.\install-vks-terminal_Windows_x86_64.exe --files . --registry REGISTRY
```

Below, `install-vks-terminal` stands for that file.

`--registry` changes where the images are pulled from, and nothing else. Every
`ghcr.io/<owner>/<path>` in `supervisor-service.yaml` becomes `REGISTRY/<path>`, and a digest stays
as it is:

| Image | From ghcr.io | From your registry |
| --- | --- | --- |
| The server | `ghcr.io/b-team-hq/vks-terminal-vcenter/vks-terminal-vcenter@sha256:...` | `REGISTRY/vks-terminal-vcenter/vks-terminal-vcenter@sha256:...` |
| Users' toolbox pods | `ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:...` | `REGISTRY/vks-terminal/vks-terminal@sha256:...` |

`--toolbox-image` still overrides the toolbox image, as given; `--registry` does not rewrite it.

## 4. Open a terminal

Sign in to the vSphere Client, open VKS Terminal and wait for a prompt. `install-vks-terminal
--status` shows that the server runs, which needs only the server's image. The first terminal is
what pulls the toolbox image; if that fails, the page shows the image and the registry's error.

### 0.4.1 and earlier: the toolbox image is not found

Up to 0.4.1 the service names the toolbox image by a tag and a digest. The Supervisor asks the
registry for the tag, which a copy by digest does not have, so the page shows
`cannot pull image ...:1.36-0.8.1@sha256:...`. Upgrade, or give your copy that tag, from a machine
that reaches your registry, with [skopeo](https://github.com/containers/skopeo):

```bash
image=REGISTRY/vks-terminal/vks-terminal
tag=1.36-0.8.1     # the tag and the digest in the error
digest=sha256:...
skopeo copy --preserve-digests docker://$image@$digest docker://$image:$tag
imgpkg tag resolve -i $image:$tag    # must print the same digest
```

Then press **Reconnect**. The digest still decides which image runs.

## Upgrade

Repeat the steps for the new release, with `--registry` again. The installer replaces the
Supervisor Service with the new version, which pulls the new images from your registry. It keeps
the other settings given at the last install (see the README), and says which.

## Switch an installation to your registry

vCenter keeps each version of the service it has been given, and the installer reuses a version
vCenter already has. So installing the version you already run, now with `--registry`, changes
nothing: it still pulls from ghcr.io. Remove the service first (`install-vks-terminal --remove`,
which also deletes its versions from vCenter), then install with `--registry`; or switch when you
upgrade to a newer version.
