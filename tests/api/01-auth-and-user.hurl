# Unauthenticated discovery endpoints & user/session lifecycle

GET {{base_url}}/api/delivery-methods
HTTP 200
[Asserts]
jsonpath "$" isCollection
jsonpath "$[*].id" contains "EV im"
jsonpath "$[*].id" contains "patch tw"

GET {{base_url}}/api/notifications/methods
HTTP 200
[Asserts]
jsonpath "$" contains "webPush"

GET {{base_url}}/api/push-info
HTTP 200
[Asserts]
jsonpath "$.applicationServerKey" isString
jsonpath "$.applicationServerKey" != ""

# Protected route without Authorization header must fail
GET {{base_url}}/api/me
HTTP 403

# Register a fresh user
POST {{base_url}}/api/register
Content-Type: application/json
{
  "name": "hurl-user-{{newUuid}}"
}
HTTP 200
[Captures]
user_secret: jsonpath "$.secret"
user_name: jsonpath "$.name"
[Asserts]
jsonpath "$.secret" isString
jsonpath "$.locale" isString

# Unknown user secret must fail with 401 and public message (not 500)
POST {{base_url}}/api/auth
Content-Type: application/json
{
  "secret": "NONEXISTENTUSER1"
}
HTTP 401
[Asserts]
jsonpath "$.message" == "unknown user"
jsonpath "$.internal" not exists

# Authenticate with the secret
POST {{base_url}}/api/auth
Content-Type: application/json
User-Agent: hurl-e2e-test/1.0
{
  "secret": "{{user_secret}}"
}
HTTP 200
[Captures]
token: jsonpath "$.token"
[Asserts]
jsonpath "$.token" != ""

# Fetch current user profile
GET {{base_url}}/api/me
Authorization: Bearer {{token}}
HTTP 200
[Asserts]
jsonpath "$.secret" == "{{user_secret}}"
jsonpath "$.name" == "{{user_name}}"

# List sessions & delete current session
GET {{base_url}}/api/me/sessions
Authorization: Bearer {{token}}
HTTP 200
[Captures]
session_id: jsonpath "$[0].id"
[Asserts]
jsonpath "$" count == 1

DELETE {{base_url}}/api/me/sessions?id={{session_id}}
Authorization: Bearer {{token}}
HTTP 204

# Deleted session token is rejected with 401
GET {{base_url}}/api/me
Authorization: Bearer {{token}}
HTTP 401

# Account deletion requires auth
DELETE {{base_url}}/api/me
HTTP 403

# Authenticate again, add a dose, export CSV, and delete the account
POST {{base_url}}/api/auth
Content-Type: application/json
{
  "secret": "{{user_secret}}"
}
HTTP 200
[Captures]
delete_token: jsonpath "$.token"

POST {{base_url}}/api/dosage/dose
Authorization: Bearer {{delete_token}}
Content-Type: application/json
{
  "deliveryMethod": "EV im",
  "dose": 4,
  "takenAt": "2026-01-01T12:00:00Z",
  "comment": "before account deletion"
}
HTTP 200

GET {{base_url}}/api/dosage/export-doses?format=e2clicker
Authorization: Bearer {{delete_token}}
Accept: text/csv
HTTP 200
[Asserts]
body contains "id,deliveryMethod,dose,takenAt,takenOffAt,comment"
body contains "before account deletion"

DELETE {{base_url}}/api/me
Authorization: Bearer {{delete_token}}
HTTP 204

# Deleted user's session and secret are permanently gone
GET {{base_url}}/api/me
Authorization: Bearer {{delete_token}}
HTTP 401

POST {{base_url}}/api/auth
Content-Type: application/json
{
  "secret": "{{user_secret}}"
}
HTTP 401
[Asserts]
jsonpath "$.message" == "unknown user"
