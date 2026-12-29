/**
 * The ORM's side of a client: what an entity is declared to be, how a row of it
 * is named, and the requests that follow from a row.
 *
 *   import { patchOf, refOf } from '@lesomnus/payday/orm'
 *
 *   await update.call(patchOf(Robot, RobotPatchRequestSchema, robot, { alias }))
 *
 * It is `@protobuf-orm/runtime`, and an app takes it from here rather than from
 * there so that it depends on `@lesomnus/payday` alone and has the one copy of
 * that runtime that payday brings: two would be two contexts to the hooks. What
 * `pd gen --ts` writes does the same.
 *
 * The runtime is in payday's package as it is packed (`bundleDependencies`)
 * while it is not on npm. An app then installs nothing from git, which npm 12
 * refuses of a dependency's dependency.
 *
 * The `EntityDesc` here is the ORM's: what the schema says of any entity.
 * payday's, with the domain and the rest that only payday says, is in
 * `@lesomnus/payday/store`, and is what an app writes.
 *
 * @module
 */

export * from '@protobuf-orm/runtime'
