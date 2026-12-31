-- Seed five named demo users, following migrations/000011_create_demo_user.up.sql.
-- Password matches the anonymous demo user's hash (anonymous@ffgif).
INSERT INTO users (id, username, fullname, email, password_hash, is_verified, role, created_at, updated_at)
VALUES
    ('00000000-0000-0000-0000-000000000002', 'bob',    'Bob',    'bob@ffgif.local',    '$2a$12$lDh/0OR0uPnZ4n6BrzJdMO6iyUKv1jjyUFxr12qSVUPToF4upHfo6', TRUE, 'user', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000003', 'alice',  'Alice',  'alice@ffgif.local',  '$2a$12$lDh/0OR0uPnZ4n6BrzJdMO6iyUKv1jjyUFxr12qSVUPToF4upHfo6', TRUE, 'user', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000004', 'susan',  'Susan',  'susan@ffgif.local',  '$2a$12$lDh/0OR0uPnZ4n6BrzJdMO6iyUKv1jjyUFxr12qSVUPToF4upHfo6', TRUE, 'user', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000005', 'labib',  'Labib',  'labib@ffgif.local',  '$2a$12$lDh/0OR0uPnZ4n6BrzJdMO6iyUKv1jjyUFxr12qSVUPToF4upHfo6', TRUE, 'user', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000006', 'faisal', 'Faisal', 'faisal@ffgif.local', '$2a$12$lDh/0OR0uPnZ4n6BrzJdMO6iyUKv1jjyUFxr12qSVUPToF4upHfo6', TRUE, 'user', NOW(), NOW())
ON CONFLICT (email) DO NOTHING;

INSERT INTO profiles (user_id, profile_pic, created_at, updated_at)
VALUES
    ('00000000-0000-0000-0000-000000000002', '', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000003', '', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000004', '', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000005', '', NOW(), NOW()),
    ('00000000-0000-0000-0000-000000000006', '', NOW(), NOW())
ON CONFLICT (user_id) DO NOTHING;

INSERT INTO quota (user_id, used_bytes, total_bytes, gif_count, gif_limit)
VALUES
    ('00000000-0000-0000-0000-000000000002', 0, 1073741824, 0, 100),
    ('00000000-0000-0000-0000-000000000003', 0, 1073741824, 0, 100),
    ('00000000-0000-0000-0000-000000000004', 0, 1073741824, 0, 100),
    ('00000000-0000-0000-0000-000000000005', 0, 1073741824, 0, 100),
    ('00000000-0000-0000-0000-000000000006', 0, 1073741824, 0, 100)
ON CONFLICT (user_id) DO NOTHING;
