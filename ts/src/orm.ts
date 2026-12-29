/**
 * What the code `pd gen --ts` writes imports of the ORM's runtime.
 *
 * `gen/entities.g.ts` is protoc-gen-orm-ts's, and takes the type of a
 * declaration from the module it is told to: this one, and not
 * `@protobuf-orm/runtime`, so that an app depends on `@lesomnus/payday` alone
 * and has the one copy of that runtime that payday brings.
 *
 * The runtime is in payday's package as it is packed (`bundleDependencies`)
 * while it is not on npm. An app then installs nothing from git, which npm 12
 * refuses of a dependency's dependency.
 *
 * It is the ORM's `EntityDesc`: what the schema says of any entity. payday's,
 * with the domain and the rest that only payday says, is in
 * `@lesomnus/payday/store`, and is what an app writes.
 *
 * @module
 */

export type { EntityDesc } from '@protobuf-orm/runtime'
