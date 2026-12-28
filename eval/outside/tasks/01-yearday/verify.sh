export PYTHONPATH=src:. PYTHONDONTWRITEBYTECODE=1
cp "$UPSTREAM/tests/test_relativedelta.py" tests/ && python -m pytest -q -p no:cacheprovider tests/test_relativedelta.py
