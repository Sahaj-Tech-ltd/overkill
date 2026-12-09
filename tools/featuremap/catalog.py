"""Hand-authored feature catalog. Every source is (file, verbatim quote <= 20 words).

build_features.py resolves each quote to its line, so line numbers are
derived from the source, never typed by hand. Surfaces are raw names
checked against docs/featuremap/raw/surfaces.json.
"""
from catalog_parts import part_site, part_backend, part_surfaces

FEATURES = part_site.FEATURES + part_backend.FEATURES + part_surfaces.FEATURES
