export PYTHONPATH=src:. PYTHONDONTWRITEBYTECODE=1
cp "$UPSTREAM/tests/test_grouping.py" tests/ && python -m pytest -q -p no:cacheprovider tests
