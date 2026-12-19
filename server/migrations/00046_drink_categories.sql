-- A category of the menu holds food or drinks (19 December 2026). Fasting
-- (ጾም) or not is said of food only: a drink is neither, so the guest page
-- shows no label on it, and the staff pages do not ask. The words are those
-- of cafe_ingredients.kind. menu_items.fasting stays as it is on a drink,
-- and means nothing there.

-- +goose Up

ALTER TABLE menu_categories
    ADD COLUMN kind text NOT NULL DEFAULT 'food' CHECK (kind IN ('food', 'drink'));

-- The categories already there, by their names: Drinks, Hot drinks, መጠጥ,
-- ቀዝቃዛ መጠጦች. Any other is food until the owner says drinks.
UPDATE menu_categories SET kind = 'drink'
WHERE name ~* '\m(drink|beverage)s?\M' OR name ~ 'መጠ[ጥጦ]' OR name_am ~ 'መጠ[ጥጦ]';

-- A branch's copy is what the cafe's category is.
UPDATE menu_categories c SET kind = s.kind
FROM menu_categories s
WHERE s.id = c.source_id AND c.kind <> s.kind;

-- +goose Down

ALTER TABLE menu_categories DROP COLUMN kind;
