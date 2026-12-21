CREATE TABLE Events (
  Id INT64 NOT NULL,
  Tenant INT64 NOT NULL,
  Occurred TIMESTAMP NOT NULL,
  Payload STRING(512) NOT NULL
) PRIMARY KEY (Id);
CREATE INDEX EventsByTenant ON Events(Tenant);
CREATE INDEX EventsByTime ON Events(Tenant, Occurred) STORING (Payload);
