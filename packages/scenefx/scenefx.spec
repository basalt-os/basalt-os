# scenefx for Basalt OS: Fedora's scenefx package (same sources, options
# and file list) plus fixes from upstream that are not in a release yet.
# SwayFX, the desktop session's compositor, renders with it.
#
# The Release is above Fedora's so that the basalt repository's build
# replaces Fedora's on dnf upgrade. When Fedora or a scenefx release
# carries the same fixes, drop this package and the swayfx Requires on it.
Name:           scenefx
Version:        0.5
Release:        2%{?dist}
Summary:        A drop-in replacement for the wlroots scene API with eye-candy effects

License:        MIT
URL:            https://github.com/wlrfx/scenefx
Source0:        %{url}/archive/refs/tags/%{version}/%{name}-%{version}.tar.gz
# Upstream commit 5c8fdc20d16a7929e2ad903ce356a9fa8e8318f1 (2026-11-19, on
# main after 0.5): wlr_scene_blur_set_transparency_mask_source(blur, NULL)
# dereferenced the NULL source when the blur node still had a mask. SwayFX
# passes NULL when a layer surface's blur_ignore_transparent turns off
# (layer_effects ... reset), and the compositor crashed on the next frame.
Patch0:         0001-avoid-null-deref-when-clearing-blur-transparency-mask.patch

BuildRequires:  gcc
BuildRequires:  meson
BuildRequires:  pkgconfig(wayland-server) >= 1.24.0
BuildRequires:  pkgconfig(wayland-protocols)
BuildRequires:  pkgconfig(wayland-scanner)
BuildRequires:  pkgconfig(wlroots-0.20) >= 0.20.0
BuildRequires:  pkgconfig(libdrm) >= 2.4.129
BuildRequires:  pkgconfig(xkbcommon) >= 1.8.0
BuildRequires:  pkgconfig(pixman-1) >= 0.43.0
BuildRequires:  pkgconfig(egl)
BuildRequires:  pkgconfig(glesv2)
BuildRequires:  pkgconfig(gbm)
BuildRequires:  pkgconfig(lcms2)

%description
scenefx is a drop-in replacement for the wlroots scene API that allows
Wayland compositors to render surfaces with eye-candy effects (blur, drop
shadows and rounded corners) while keeping the simplicity of the standard
wlroots scene API. SwayFX renders with it.

%package devel
Summary:        Development files for %{name}
Requires:       %{name}%{?_isa} = %{version}-%{release}
Requires:       pkgconfig(wlroots-0.20)

%description devel
Header files and pkgconfig data needed to build Wayland compositors
against scenefx.

%prep
%autosetup -p1 -n %{name}-%{version}

%build
%meson -Dexamples=false
%meson_build

%install
%meson_install

%files
%license LICENSE
%doc README.md
%{_libdir}/libscenefx-%{version}.so

%files devel
%{_libdir}/pkgconfig/scenefx-%{version}.pc
%{_includedir}/scenefx-%{version}/

%changelog
* Fri Dec 04 2026 Basalt OS developers - 0.5-2
- Backport upstream 5c8fdc20: no NULL dereference when a blur node's
  transparency mask is cleared (SwayFX crashed on the next frame after
  layer_effects reset on a layer with blur_ignore_transparent).

* Mon Sep 07 2026 Damian Daniel <damian@danielovci.net> - 0.5-1
- Initial packaging
