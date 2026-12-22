CREATE TABLE Singers (
  SingerId INT64 NOT NULL,
  Name STRING(MAX)
) PRIMARY KEY (SingerId);

CREATE PROTO BUNDLE (
  `examples.shipping.Order`,
  `examples.shipping.Order.Address`,
  `examples.shipping.Order.Item`,
  `examples.user.User.UserType`
);

CREATE TABLE Extended (
  Id INT64 NOT NULL,
  Info `examples.shipping.Order`,
  Status `examples.user.User.UserType`,
  History ARRAY<`examples.user.User.UserType`>,
  Messages ARRAY<`examples.shipping.Order`>,
  Token UUID NOT NULL,
  Payload JSON NOT NULL,
  MaybeToken UUID,
  MaybePayload JSON,
  Kind `examples.user.User.UserType` NOT NULL
) PRIMARY KEY (Id);

CREATE TABLE ShardedSingers (
  Shard INT64 AS (MOD(SingerId, 4)) STORED,
  SingerId INT64 NOT NULL HIDDEN,
  Name STRING(MAX)
) PRIMARY KEY (Shard, SingerId);
