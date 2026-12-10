-- name: GetTable :one
-- What a sticker opens: its table, only while the table, its area and its
-- branch are switched on. A code that was replaced is in no row.
SELECT c.name      AS cafe_name,
       c.languages AS cafe_languages,
       b.name      AS branch_name,
       t.number,
       a.name      AS area_name,
       a.name_am   AS area_name_am
FROM tables t
JOIN areas a    ON a.id = t.area_id
JOIN branches b ON b.id = t.branch_id
CROSS JOIN cafe c
WHERE t.sticker_code = $1
  AND t.active AND a.active AND b.active;
