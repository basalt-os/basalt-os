# AppStream: software centers and the package catalog

Software centers (GNOME Software, KDE Discover, `appstreamcli search`, and
the Basalt app center later) do not read RPM metadata to list software.
They read an AppStream catalog: one entry per component (an application, a
command line tool, the operating system) with its name, summary,
description, icon, screenshots and the package that installs it. A
package describes its components in `/usr/share/metainfo/ID.metainfo.xml`;
the repository gathers those files into a catalog that clients download
with the rest of the repository metadata.

Every RPM repository on https://obpkg.org carries that catalog from the
next signing on. This page says how it is built, how a package describes a
component, and how to check it.

## What clients read (Fedora 44, tested)

The catalog is two records in `repodata/repomd.xml`:

| Record | File | Content |
|---|---|---|
| `appstream` | `<sha256>-appstream.xml.gz` | the catalog, AppStream XML 1.0, one `<component>` with `<pkgname>` per component |
| `appstream-icons` | `<sha256>-appstream-icons.tar.gz` | cached icons: `48x48/`, `64x64/`, `128x128/` and the `@2` sizes |

Both names carry the checksum, so they never change content: the CDN rule
for repodata blobs (30 days, immutable) holds for them, and only
`repomd.xml` (60 seconds) points at a new catalog. `upload.sh` sends them
with the other blobs, before `repomd.xml`.

What reads them, as tested in Fedora 44 containers:

- GNOME Software 50 refreshes through its dnf5 plugin and
  dnf5daemon-server, which download both records with the repository
  metadata; libdnf5's appstream plugin (which gnome-software requires)
  installs them in `/var/cache/swcatalog/xml/<repository id>.xml` and
  `/var/cache/swcatalog/icons/<repository id>/`. PackageKit (its dnf5
  backend, `pkcon refresh force`) does the same. The catalog's origin is
  rewritten to the client's repository id, so it does not need to match.
- GNOME Software then finds the components by name, summary and keywords
  and shows their page (icon, summary, description, the repository it
  comes from, Install). It lists `desktop-application` and
  `operating-system` components; it leaves out `console-application`
  components by design (its log says "app invalid as console"), so a
  command line tool is found by `appstreamcli` and other readers that list
  console applications, not by GNOME Software.
- `appstreamcli search` and `appstreamcli get` read the same cache.
- The dnf command line does not download the catalog unless asked
  (`optional_metadata_types` in Fedora 44 is `comps,updateinfo`): a plain
  `dnf upgrade` reads the same repository as before and ignores the new
  records. `dnf makecache --setopt=optional_metadata_types=comps,updateinfo,appstream`
  fetches it, and libdnf5's appstream plugin installs it as above.

## How the catalog is built

`scripts/release/appstream-catalog.sh REPO_DIR ORIGIN` runs after
`createrepo_c` and before `repomd.xml` is signed:

1. lists the newest version of each package from the repository's own
   metadata (`dnf repoquery --latest-limit=1`), so older versions that
   `merge-published.sh` keeps do not add stale entries;
2. for each package that ships `/usr/share/metainfo/*.xml`, unpacks only
   the metadata, desktop files and icons;
3. runs `appstreamcli compose` on each package: it validates the metadata,
   merges the desktop entry, renders the cached icons, and leaves out (and
   reports) a component that fails;
4. adds `<pkgname>` to each component and writes one catalog;
5. replaces any earlier `appstream` and `appstream-icons` records with
   `modifyrepo_c` (gzip, checksum-named files).

It needs no network. `sign.sh` runs it in the signer container (the image
now also holds `appstream-compose`, `python3` and `cpio`; its tag carries a
digest of the tool list, so the first signing after this change builds a
new image by itself), on the binary tree only. The verification step then
fetches the catalog through dnf, which checks it against the signed
`repomd.xml`, and prints how many components it holds. `scripts/repo.sh`
(lab repositories and `scripts/dev/dev-repo.sh`, which publishes through
it) runs the same step. A repository whose packages ship no metadata gets
no records.

Why `appstreamcli compose`: Fedora 44's `appstream-builder`
(libappstream-glib) drops `console-application` components without a word,
and its `appstream-generator` aborts on start (it requires a newer libfyaml
than Fedora ships). `compose` is the AppStream project's own tool and
handles every component type.

## Components today

| Package | Repository | Component | Type | Desktop file and icon |
|---|---|---|---|---|
| basalt-release | basalt | `org.basalt-os.basalt` | operating-system | not needed |
| basalt-assistant | basalt, basalt-testing | `org.basalt_os.Assistant` | console-application | not needed |
| basalt-agent | basalt, basalt-testing | `org.basalt_os.Agent` | console-application | not needed |
| basalt-prompt | basalt | `org.basalt_os.Prompt` | console-application | not needed |
| basalt-shell | basalt-testing | `org.basalt_os.Shell` | desktop-application | `org.basalt.Settings.desktop`; the Basalt mark as its catalog icon |
| basalt-security-activity | basalt-testing | `org.basalt_os.SecurityActivity` | desktop-application | yes |
| cotty | basalt-testing, apt testing | `org.openbasalt.cotty` | desktop-application | yes (`Terminal=true`: the session manager) |

The metadata of basalt-shell, basalt-security-activity and cotty lives in
their own repositories (basalt-os/basalt-shell, basalt-os/basalt-apps,
openbasalt/cotty); the rest
lives next to each spec here. A package's metadata reaches the catalog when
that package is next built with a new version: an unchanged version keeps
the published RPM (see Later publishes in docs/publishing.md).

## Adding a component

1. Pick the id: reverse DNS under a domain of the project, with an
   underscore for the hyphen (`org.basalt_os.Name` for Basalt OS,
   `org.openbasalt.name` for OpenBasalt projects). The operating system is
   the exception: AppStream derives `org.basalt-os.basalt` from os-release.
2. Write `ID.metainfo.xml.in` next to the spec (or in `dist/` when the
   build packs the package directory). Required: `metadata_license`
   CC0-1.0, `project_license`, `name`, `summary`, `description`,
   `developer`, `url` (homepage, bugtracker, vcs-browser), `categories`,
   `provides/binary` for each command or `launchable` for a desktop entry,
   `content_rating type="oars-1.1"` (empty when nothing applies), and
   `<release version="@VERSION@" date="@DATE@"/>`. English first, Brazilian
   Portuguese inline with `xml:lang="pt-BR"`. Screenshots only with an
   image that is already public on basalt-os.org or openbasalt.org. Text
   in the project's style: no comparisons, only what the software does
   today, and a plain note when it is pre-release.
3. Type: `desktop-application` for a program with a window (it needs a
   desktop file and an icon shipped by the same package; compose drops a
   desktop application whose icon only exists in an icon theme), and for a
   terminal program people start from a launcher (a desktop file with
   `Terminal=true`). `console-application` for commands.
4. In the spec: fill in `@VERSION@` with `%{version}` and `@DATE@` with
   the date of `SOURCE_DATE_EPOCH` (the newest changelog entry) in
   `%install`, list the file in `%files`, and validate it in `%check`:

   ```
   appstreamcli validate --no-net %{buildroot}%{_metainfodir}/ID.metainfo.xml
   desktop-file-validate %{buildroot}%{_datadir}/applications/ID.desktop
   ```

   Add `BuildRequires: appstream` (and `desktop-file-utils`), and the
   same packages to the `dnf install` line of the package's build script.

## Checking

- One file: `appstreamcli validate --no-net --pedantic FILE` (pedantic
  hints are advice; warnings and errors fail `%check`).
- A repository: run `appstream-catalog.sh` on a directory of RPMs after
  `createrepo_c`, in a Fedora container with `createrepo_c
  appstream-compose python3 cpio`; it prints each package's problems and
  the number of components.
- A client: point a Fedora 44 container at the repository, run
  `pkcon refresh force` (PackageKit) or `dnf makecache` with
  `optional_metadata_types` including `appstream`, then
  `appstreamcli search NAME`.

## Not covered yet

- The apt repository has no DEP-11 catalog (`Components-<arch>.yml.gz`
  and icon archives referenced from `Release`). The cotty .deb already
  ships its metainfo, launcher and icon; the catalog step for `sign-apt.sh` is a follow-up.
- Screenshots exist for the shell and Security and Activity only.
- GNOME Software lists no `console-application`; a command line tool shows
  there only with a launcher (a desktop file with `Terminal=true`), which
  is a product decision per tool.
- GNOME Software marks our packages "Provided by a third party" because the
  Basalt repositories are not in its `official-repos` setting
  (`org.gnome.software`); the desktop edition's gschema override can list
  them.
- The operating system component has no icon yet (`basalt-release` ships
  none; `basalt-logos` has the mark).
