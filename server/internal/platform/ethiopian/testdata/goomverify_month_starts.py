"""Makes goomverify-month-starts.txt from Goom Verify's own conversion.

Goom Verify converts dates in backend/app/reports/period_text.py,
ethiopian(). This runs that function, as it is in Goom Verify's repository,
on every day from 1950 to 2150, and writes the days that begin an Ethiopian
month: the test checks every day between them.

    python -I goomverify_month_starts.py <goomverify-backend>/backend/app/reports/period_text.py > goomverify-month-starts.txt
"""

import importlib.util
import sys
from datetime import date, timedelta

spec = importlib.util.spec_from_file_location("period_text", sys.argv[1])
period_text = importlib.util.module_from_spec(spec)
spec.loader.exec_module(period_text)

print("# Goom Verify's ethiopian() (backend/app/reports/period_text.py): the Gregorian day")
print("# that begins each Ethiopian month, 1950 to 2150. Made by goomverify_month_starts.py.")
d = date(1950, 1, 1)
while d <= date(2150, 12, 31):
    year, month, day = period_text.ethiopian(d)
    if day == 1:
        print(f"{d.isoformat()} {year:04d}-{month:02d}-01")
    d += timedelta(days=1)
