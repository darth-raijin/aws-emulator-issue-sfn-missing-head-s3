# Step Functions HeadObject drops S3 metadata

AWS Emulator 1.0.1299 returns user metadata from S3 `HeadObject`.
The same call through a Step Functions SDK task succeeds and omits `Metadata`.

Requires Go 1.26.3+ and Docker.

```sh
go test -v ./...
```

Expect one failed assertion showing the missing metadata.

# Issue
https://github.com/aws/aws-emulator/issues/943
